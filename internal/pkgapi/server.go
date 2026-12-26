// Package pkgapi is the GraphQL Package API of Spec 7.7 (EE-157 to EE-164):
// the engine behind the three GraphQL operations of Spec 7.3.1 (rows 5, 23
// and 24). restapi authenticates the caller, checks the switches, reads the
// body under the limit of Spec 7.1 and resolves the scope from the path; it
// then calls Server.Serve, which implements pkgindex.GraphQL.
//
// gqlgen generates the two exec packages packagesgql and repositorygql
// schema-first from the MIT SDL copies of third_party/mend/ (ADR-002,
// Design choice: M5 Q-1); see generate.go. The engine uses the gqlgen
// executor only, not its HTTP transport, because Spec 7.7 sets the status
// codes and the media types itself.
package pkgapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/errcode"
	"github.com/99designs/gqlgen/graphql/executor"
	"github.com/99designs/gqlgen/graphql/handler/extension"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vektah/gqlparser/v2/lexer"
	"github.com/vektah/gqlparser/v2/parser"
	"github.com/vektah/gqlparser/v2/validator"
	"github.com/vektah/gqlparser/v2/validator/rules"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/pkgapi/packagesgql"
	"github.com/coderpunch/plumbline/internal/pkgapi/repositorygql"
	"github.com/coderpunch/plumbline/internal/pkgindex"
)

// The extensions.code values of Spec 7.7 "Transport and limits" that
// Plumbline sets itself; GRAPHQL_PARSE_FAILED and GRAPHQL_VALIDATION_FAILED
// are the codes of gqlgen (errcode), and COMPLEXITY_LIMIT_EXCEEDED is the
// code of its extension FixedComplexityLimit, which the cost check of
// Serve sets in its place.
const (
	CodeBadUserInput       = "BAD_USER_INPUT"
	CodeInvalidCursor      = "INVALID_CURSOR"
	CodeQueryTooDeep       = "QUERY_TOO_DEEP"
	CodeComplexityExceeded = "COMPLEXITY_LIMIT_EXCEEDED"
	CodeInternal           = "INTERNAL_SERVER_ERROR"
)

// The values of the label result of plumbline_graphql_requests_total (Spec
// 10.4.4; Design choice: M5 Q-31).
const (
	resultOK            = "ok"
	resultError         = "error"
	resultRejectedDepth = "rejected-depth"
	resultRejectedCost  = "rejected-cost"
)

// IntrospectionMaxDepth is the fixed depth limit of the fields of the
// subtree of __schema and __type (Spec 7.7 "Depth limit"): the standard
// introspection query of the GraphQL tools nests 13 to 15 levels.
const IntrospectionMaxDepth = 16

// DefaultTimeLimit is the time limit of one request, from the start of the
// handler (Spec 7.7 "Time limit", initial 10 s).
const DefaultTimeLimit = 10 * time.Second

// ParserTokenLimit is the largest number of tokens of a query document.
// Design choice: Spec 7.7 sets no token limit. 10000 tokens is about 30
// times the standard introspection query; the parser stops above it, so a
// body of 1 MiB of brackets cannot drive the parser and the validator
// (a parse error, GRAPHQL_PARSE_FAILED). The parser also stops at selection
// sets, list and object values and list types nested deeper than
// parser.MaxNestingDepth (1000) levels in total, with the same parse error;
// that check runs before the depth limit (Spec 7.7 "Parser limit", ADR-039).
const ParserTokenLimit = 10000

// MaxSelections is the largest number of selections (fields and fragment
// spreads, counted as written; a spread is not expanded) of a query
// document, in all its operations and fragment definitions. A document
// with more selections gets 400 with GRAPHQL_VALIDATION_FAILED after the
// depth limit and before the validation, in both modes.
//
// Spec 7.7 "Parser limit" (ADR-039) and Spec 11 TM-11: the validation
// of gqlparser compares same-named sibling fields, and the fragment
// spreads of one selection set, in pairs (OverlappingFieldsCanBeMerged)
// and returns one error for each pair that conflicts, so a document under
// the token limit with 10000 sibling fields costs seconds of CPU and
// gigabytes of memory before the cost limit runs.
// The standard introspection query has 69 selections and a query of all
// Usage fields with updateTargets 36. With 300, the largest message of a
// conflict needs about 20 MiB while the rule makes it, and the worst
// document that was measured (100 operations that spread one fragment with
// 200 conflicting fields) takes 0.7 s of CPU. Like the depth limit, the
// refusal is 400 in both modes.
const MaxSelections = 300

// MaxResponseErrors is the largest number of errors of a response: a
// document within MaxSelections can still have tens of thousands of
// conflicting pairs, and an operation one error for each of its aliased
// root fields. The first MaxResponseErrors errors are kept (Spec 7.7
// "Parser limit", ADR-039).
const MaxResponseErrors = 100

// MaxMessageBytes is the size at which the message of a validation error is
// cut (Spec 7.7 "Parser limit", ADR-039).
const MaxMessageBytes = 1000

// MaxNameLength is the largest length in bytes of a name in a query
// document, for example an alias. A document with a longer name gets 400
// with GRAPHQL_VALIDATION_FAILED before the validation, in both modes (Spec
// 7.7 "Parser limit", ADR-039; Spec 11.5.2 TM-11): the message of one field
// conflict repeats the alias of each pair of subfields.
const MaxNameLength = 255

// Acquire gets one database connection for a request and returns the
// function that releases it. PoolAcquire adapts a pgxpool.Pool.
type Acquire func(ctx context.Context) (q pkgindex.Querier, release func(), err error)

// PoolAcquire returns the Acquire of a pool.
func PoolAcquire(p *pgxpool.Pool) Acquire {
	return func(ctx context.Context) (pkgindex.Querier, func(), error) {
		c, err := p.Acquire(ctx)
		if err != nil {
			return nil, nil, err
		}
		return c, c.Release, nil
	}
}

// Options configure a Server.
type Options struct {
	// Store reads the package index (pkgindex.Store of group G1).
	Store pkgindex.Store
	// Acquire gets the database connection of a request before the
	// operation starts (Spec 7.7 "Faults").
	Acquire Acquire
	// MaxDepth is api.graphql.maxDepth, MaxCost api.graphql.maxCost (Spec
	// 9.2, Spec 7.7).
	MaxDepth, MaxCost int
	// TimeLimit is the time limit of a request; 0 means DefaultTimeLimit.
	TimeLimit time.Duration
	// Requests is plumbline_graphql_requests_total{endpoint,result}
	// (metrics.API.GraphQLRequests); nil counts nothing.
	Requests *prometheus.CounterVec
	// Log receives the internal faults; the response never holds their
	// text (Spec 7.2).
	Log *slog.Logger
}

// Server is the GraphQL engine. It implements pkgindex.GraphQL.
type Server struct {
	o Options
	// packages serves packages.graphql (system and org endpoints),
	// repository serves repository-packages.graphql (repo endpoint).
	packages, repository engine
	log                  *slog.Logger
	// slots holds one element for each request in Serve (MaxOperations).
	slots chan struct{}
}

// engine is the executor of one schema, the schema for the validation and
// the executable schema for the cost check.
type engine struct {
	exec   *executor.Executor
	es     graphql.ExecutableSchema
	schema *ast.Schema
}

var _ pkgindex.GraphQL = (*Server)(nil)

// New returns a Server for o.
func New(o Options) (*Server, error) {
	switch {
	case o.Store == nil:
		return nil, errors.New("pkgapi: Store is nil")
	case o.Acquire == nil:
		return nil, errors.New("pkgapi: Acquire is nil")
	case o.MaxDepth < 1 || o.MaxCost < 1:
		return nil, fmt.Errorf("pkgapi: maxDepth %d and maxCost %d must be at least 1", o.MaxDepth, o.MaxCost)
	}
	if o.TimeLimit <= 0 {
		o.TimeLimit = DefaultTimeLimit
	}
	s := &Server{o: o, log: o.Log, slots: make(chan struct{}, MaxOperations)}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	root := resolver{s: s}

	pc := packagesgql.Config{Resolvers: root}
	pc.Complexity.Query.SearchPackages = func(child int, _, _ *string, _, _, _ *bool, first *int, _ *string) int {
		return listCost(child, first)
	}
	pc.Complexity.Query.SearchUsages = func(child int, _, _, _, _, _, _, _ *string, _, _, _ *bool, first *int, _ *string) int {
		return listCost(child, first)
	}
	rc := repositorygql.Config{Resolvers: root}
	rc.Complexity.RepositoryQuery.SearchUsages = func(child int, _, _, _, _, _, _, _ *string, _, _, _ *bool, first *int, _ *string) int {
		return listCost(child, first)
	}
	s.packages = s.newExecutor(packagesgql.NewExecutableSchema(pc))
	s.repository = s.newExecutor(repositorygql.NewExecutableSchema(rc))
	return s, nil
}

// newExecutor makes the gqlgen executor of one schema: introspection on
// (Spec 7.7 "Introspection"), the time limit and the memory budget at each
// field (Spec 7.7 "Time limit", "Memory budget"), the parser token limit,
// the recover function and the error presenter. The complexity limit is the
// check of operationCost in Serve, before the executor (Spec 7.7
// "Complexity limit", ADR-039): the gqlgen extension FixedComplexityLimit
// is not used, because its walker expands each fragment spread again and
// does not read the context.
func (s *Server) newExecutor(es graphql.ExecutableSchema) engine {
	e := executor.New(es)
	e.Use(extension.Introspection{})
	e.AroundFields(s.fieldLimits)
	e.SetParserTokenLimit(ParserTokenLimit)
	e.SetQueryCache(checkedDocument{})
	e.SetRecoverFunc(s.recover)
	e.SetErrorPresenter(s.presentError)
	return engine{exec: e, es: es, schema: es.Schema()}
}

// listCost is the complexity of searchPackages and searchUsages (Spec 7.7
// "Complexity limit"; Design choice: M5 Q-22): 1 + (cost of the children)
// x min(max(first, 1), 10000), with first 50 (the SDL default) when the
// argument is absent or null.
//
// The product saturates at the largest int, as the sums of gqlgen do: a
// product that wraps around would admit a document of any cost (2^58
// children times first 64 is 2^64).
func listCost(child int, first *int) int {
	n := defaultFirst
	if first != nil {
		n = *first
	}
	n = min(max(n, 1), maxFirst)
	if child > (math.MaxInt-1)/n {
		return math.MaxInt
	}
	return 1 + child*n
}

// fieldLimits runs around each field (gqlgen calls the field middleware for
// every field except __typename, also for the fields of introspection,
// whose resolvers and marshalling do not read the context). After the end
// of the time limit or of the client connection, the field gets the error
// of timeLimitOrInternal and null, and its children do not resolve (Spec
// 7.7 "Time limit": "The engine checks the context of the request before
// each field resolves"; Spec 11.5.2 TM-11; ADR-039). The value of the field
// counts against the memory budget of the operation before gqlgen makes its
// children; above the budget no more field resolves (Spec 7.7 "Memory
// budget").
func (s *Server) fieldLimits(ctx context.Context, next graphql.Resolver) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, s.timeLimitOrInternal(ctx, err)
	}
	b := requestFrom(ctx).budget
	if b.over.Load() {
		return nil, errOverBudget
	}
	v, err := next(ctx)
	if err != nil {
		return nil, err
	}
	if !b.spendValue(graphql.GetFieldContext(ctx).Field.Selections, v) {
		return nil, errOverBudget
	}
	return v, nil
}

// recover turns a panic of a resolver into an internal error; the value
// and the stack go to the log only.
func (s *Server) recover(_ context.Context, v any) error {
	s.log.Error("graphql resolver panic", "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
	return internalError("internal error")
}

// presentError keeps a GraphQL error that has a code and turns every other
// error into the one of timeLimitOrInternal (Spec 7.2: no internal text in
// a response), for example the context error of a list that gqlgen stops
// after the end of the time limit. It drops each error after the first
// MaxResponseErrors of the operation, and each error of an operation above
// its memory budget (gqlgen skips a nil error): the fields that did not
// resolve yet, of which a list can have thousands, must not fill the memory
// with errors that the answer does not hold.
func (s *Server) presentError(ctx context.Context, err error) *gqlerror.Error {
	if req := requestFrom(ctx); req != nil && (req.budget.over.Load() || req.errors.Add(1) > MaxResponseErrors) {
		return nil
	}
	if ge, ok := errors.AsType[*gqlerror.Error](err); ok {
		if _, has := ge.Extensions["code"]; has {
			return graphql.DefaultErrorPresenter(ctx, err)
		}
	}
	ge := s.timeLimitOrInternal(ctx, err)
	ge.Path = graphql.GetPath(ctx)
	return ge
}

// internalError is a GraphQL error with the code INTERNAL_SERVER_ERROR.
func internalError(msg string) *gqlerror.Error {
	return &gqlerror.Error{Message: msg, Extensions: map[string]any{"code": CodeInternal}}
}

// codedError is a GraphQL error with an extensions.code.
func codedError(code, msg string) *gqlerror.Error {
	return &gqlerror.Error{Message: msg, Extensions: map[string]any{"code": code}}
}

// request is the state of one request that the resolvers read from the
// context: the scope from the path and the database connection. gqlgen can
// resolve root fields at the same time; mu serializes the statements on the
// one connection (a pgx connection runs one statement at a time).
type request struct {
	scope pkgindex.Scope
	mu    sync.Mutex
	q     pkgindex.Querier
	// budget is the memory budget of the operation; errors counts its
	// errors (presentError).
	budget *budget
	errors atomic.Int64
}

type requestKey struct{}

func requestFrom(ctx context.Context) *request {
	r, _ := ctx.Value(requestKey{}).(*request)
	return r
}

// checkedDocument is the query cache of the executors: it returns the
// document that Serve has already parsed and validated for this request,
// so CreateOperationContext does not parse and validate it again. It holds
// nothing across requests.
type checkedDocument struct{}

type documentKey struct{}

type checked struct {
	query string
	doc   *ast.QueryDocument
}

func (checkedDocument) Get(ctx context.Context, query string) (*ast.QueryDocument, bool) {
	if c, ok := ctx.Value(documentKey{}).(checked); ok && c.query == query {
		return c.doc, true
	}
	return nil, false
}

func (checkedDocument) Add(context.Context, string, *ast.QueryDocument) {}

// graphqlRequest is GraphqlRequest (OA:L2216-L2242). Each member stays raw
// for the type checks of Spec 7.7 "Request errors".
type graphqlRequest struct {
	Query         json.RawMessage `json:"query"`
	Variables     json.RawMessage `json:"variables"`
	OperationName json.RawMessage `json:"operationName"`
	Extensions    json.RawMessage `json:"extensions"`
}

// decodeRequest reads the body (Spec 7.7 "Request"; M5 C-14): a JSON object
// with only the four members; query a string; variables an object or null;
// operationName a string or null; extensions an object or null (ignored).
// An absent member is the same as null. The error message is for the
// client and holds no internal text.
func decodeRequest(body []byte) (*graphql.RawParams, error) {
	var req graphqlRequest
	if err := apierr.DecodeStrictBytes(body, &req); err != nil {
		var ae *apierr.Error
		if errors.As(err, &ae) {
			return nil, errors.New(ae.Message)
		}
		return nil, errors.New("invalid JSON body")
	}
	p := &graphql.RawParams{}
	if err := json.Unmarshal(req.Query, &p.Query); err != nil || !isKind(req.Query, '"') {
		return nil, errors.New("query must be a string")
	}
	if !isNull(req.OperationName) {
		if !isKind(req.OperationName, '"') || json.Unmarshal(req.OperationName, &p.OperationName) != nil {
			return nil, errors.New("operationName must be a string or null")
		}
	}
	if !isNull(req.Variables) {
		if !isKind(req.Variables, '{') {
			return nil, errors.New("variables must be an object or null")
		}
		d := json.NewDecoder(bytes.NewReader(req.Variables))
		d.UseNumber() // as the gqlgen transports: integers keep their precision
		if err := d.Decode(&p.Variables); err != nil {
			return nil, errors.New("variables must be an object or null")
		}
	}
	if !isNull(req.Extensions) && !isKind(req.Extensions, '{') {
		return nil, errors.New("extensions must be an object or null")
	}
	return p, nil
}

func isNull(raw json.RawMessage) bool { return len(raw) == 0 || string(raw) == "null" }

func isKind(raw json.RawMessage, first byte) bool { return len(raw) > 0 && raw[0] == first }

// outcome is the answer of a request that did not reach the executor: the
// HTTP status, the errors and the metric result.
type outcome struct {
	status int
	errs   gqlerror.List
	result string
}

// Serve answers one GraphQL request (Spec 7.7 "Transport and limits").
func (s *Server) Serve(w http.ResponseWriter, r *http.Request, c pkgindex.GraphQLCall) {
	ctx, cancel := context.WithTimeout(r.Context(), s.o.TimeLimit)
	defer cancel()
	// Spec 7.7 "Memory budget": at most MaxOperations requests at the same
	// time. The place covers the parse and the validation, whose work a
	// document within the limits can also make large, and the write of the
	// response, because a slow client holds the answer in memory up to the
	// write deadline (Spec 7.1). The wait counts for the time limit.
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-ctx.Done():
		s.count(c.Endpoint, resultError)
		apierr.WriteInternal(w, r, s.log, fmt.Errorf("graphql %s: wait for the other requests: %w", c.Endpoint, ctx.Err()))
		return
	}
	ctx = graphql.StartOperationTrace(ctx) // the gqlgen executor needs the start time
	eng := s.packages
	if c.Endpoint == pkgindex.EndpointRepo {
		eng = s.repository
	}
	jsonMode := c.Mode == string(apierr.ModeEE) && !pkgindex.WantsGraphQLResponse(r)

	params, doc, refused := s.check(ctx, eng, c.Body, jsonMode)
	if refused != nil {
		s.count(c.Endpoint, refused.result)
		writeResponse(w, r, refused.status, refused.errs, nil)
		return
	}
	ctx = context.WithValue(ctx, documentKey{}, checked{query: params.Query, doc: doc})
	opCtx, errs := eng.exec.CreateOperationContext(ctx, params)
	if errs != nil {
		// A variable that does not coerce: 400 in both modes (Spec 7.7
		// "Request errors").
		s.count(c.Endpoint, resultError)
		writeResponse(w, r, http.StatusBadRequest, errs, nil)
		return
	}

	// Spec 7.7 "Faults": the database connection before the operation
	// starts; a fault there, or the end of the time limit, is 500 internal.
	q, release, err := s.o.Acquire(ctx)
	if err == nil && ctx.Err() != nil {
		release()
		err = ctx.Err()
	}
	if err != nil {
		s.count(c.Endpoint, resultError)
		apierr.WriteInternal(w, r, s.log, fmt.Errorf("graphql %s: get a database connection: %w", c.Endpoint, err))
		return
	}
	// The connection goes back to the pool when the operation ends, before
	// the response is written: a slow client must not hold one of the
	// connections of the pool (Spec 9.2 database.maxConnections) up to the
	// write deadline. The deferred call covers a panic; the release runs
	// once.
	release = sync.OnceFunc(release)
	defer release()
	b := newBudget(s.o.MaxCost, doc)
	b.spendObjects(1, opCtx.Operation.SelectionSet) // the root object
	ctx = context.WithValue(ctx, requestKey{}, &request{scope: c.Scope, q: q, budget: b})

	handler, ctx := eng.exec.DispatchOperation(ctx, opCtx)
	resp := handler(ctx)
	release()
	if resp == nil { // only after the end of the context
		resp = &graphql.Response{Errors: gqlerror.List{internalError("time limit")}}
	}
	result := resultOK
	switch {
	case b.over.Load():
		// Spec 7.7 "Memory budget": no partial answer, and one error.
		resp = &graphql.Response{Data: json.RawMessage("null"), Errors: gqlerror.List{codedError(CodeComplexityExceeded,
			fmt.Sprintf("the operation is above its memory budget of %d bytes; use a smaller first or select fewer fields", b.limit))}}
		result = resultRejectedCost
	case len(resp.Errors) > 0:
		result = resultError
	}
	s.count(c.Endpoint, result)
	writeResponse(w, r, http.StatusOK, resp.Errors, resp.Data)
}

// check runs the steps of a request before the executor: the strict decode
// (BAD_REQUEST), the parse, the operation type and the operation name, the
// depth limit, the validation of the document, the JSON types of the
// variables and the cost. jsonMode is the ee mode with application/json,
// where a parse or validation error gets 200 (Spec 7.7 "Request errors";
// Design choice: M5 Q-24).
func (s *Server) check(ctx context.Context, eng engine, body []byte, jsonMode bool) (*graphql.RawParams, *ast.QueryDocument, *outcome) {
	schema := eng.schema
	params, err := decodeRequest(body)
	if err != nil {
		return nil, nil, &outcome{http.StatusBadRequest, gqlerror.List{codedError(pkgindex.CodeBadRequest, err.Error())}, resultError}
	}
	documentError := func(errs gqlerror.List) *outcome {
		status := http.StatusBadRequest
		if jsonMode {
			status = http.StatusOK
		}
		return &outcome{status, errs, resultError}
	}
	requestError := func(code, msg string) *outcome {
		return &outcome{http.StatusBadRequest, gqlerror.List{codedError(code, msg)}, resultError}
	}

	doc, perr := parser.ParseQueryWithTokenLimit(&ast.Source{Input: params.Query}, ParserTokenLimit)
	if perr != nil {
		ge, ok := errors.AsType[*gqlerror.Error](perr)
		if !ok {
			ge = gqlerror.Wrap(perr)
		}
		errcode.Set(ge, errcode.ParseFailed)
		return nil, nil, documentError(gqlerror.List{ge})
	}
	if len(doc.Operations) == 0 {
		return nil, nil, documentError(gqlerror.List{codedError(errcode.ValidationFailed, "no operation provided")})
	}
	// Spec 7.7 "Operation types": query only. Each operation of the
	// document counts, so a mutation never reaches the validation.
	for _, op := range doc.Operations {
		if op.Operation != ast.Query {
			return nil, nil, requestError(errcode.ValidationFailed, fmt.Sprintf("operation type %s is not supported: query only", op.Operation))
		}
	}
	op := doc.Operations.ForName(params.OperationName)
	if op == nil {
		msg := "operation " + params.OperationName + " not found"
		if params.OperationName == "" {
			msg = "operationName is required for a document with more than one operation"
		}
		return nil, nil, requestError(errcode.ValidationFailed, msg)
	}
	// Spec 7.7 "Depth limit": on the parsed document, before the run.
	data, intro := operationDepth(doc, op)
	if data > s.o.MaxDepth || intro > IntrospectionMaxDepth {
		return nil, nil, &outcome{http.StatusBadRequest, gqlerror.List{codedError(CodeQueryTooDeep,
			fmt.Sprintf("the query is deeper than the limit of %d levels (%d for introspection)", s.o.MaxDepth, IntrospectionMaxDepth))}, resultRejectedDepth}
	}
	// The selection limit (MaxSelections): before the validation.
	if n := documentSelections(doc); n > MaxSelections {
		return nil, nil, requestError(errcode.ValidationFailed,
			fmt.Sprintf("the document has %d selections, above the limit of %d", n, MaxSelections))
	}
	if n := longestName(params.Query); n > MaxNameLength {
		return nil, nil, requestError(errcode.ValidationFailed,
			fmt.Sprintf("the document has a name of %d bytes, above the limit of %d", n, MaxNameLength))
	}
	if errs := validate(schema, doc); len(errs) > 0 {
		return nil, nil, documentError(errs)
	}
	// Spec 7.7 "Request errors": a variable that does not coerce gets 400
	// in both modes.
	if ge := checkVariables(op, params.Variables); ge != nil {
		return nil, nil, &outcome{http.StatusBadRequest, gqlerror.List{ge}, resultError}
	}
	// Spec 7.7 "Complexity limit": the cost rule of gqlgen with the
	// subtree of __schema counted, on the coerced variables, without the
	// exponential walk of nested fragment spreads (operationCost). A
	// variable that does not coerce is left to the executor, which answers
	// it as before.
	if vars, err := validator.VariableValues(schema, op, params.Variables); err == nil {
		if cost := operationCost(ctx, eng.es, op, vars); cost > s.o.MaxCost {
			// The message and the code of the gqlgen extension
			// FixedComplexityLimit.
			ge := gqlerror.Errorf("operation has complexity %d, which exceeds the limit of %d", cost, s.o.MaxCost)
			errcode.Set(ge, CodeComplexityExceeded)
			return nil, nil, &outcome{http.StatusBadRequest, gqlerror.List{ge}, resultRejectedCost}
		}
	}
	return params, doc, nil
}

// longestName is the length of the longest name token of a document that
// parsed. It reads the tokens again, because the names are in many places
// of the parsed document.
func longestName(query string) int {
	n := 0
	for lex := lexer.New(&ast.Source{Input: query}); ; {
		tok, err := lex.ReadToken()
		if err != nil || tok.Kind == lexer.EOF {
			return n
		}
		if tok.Kind == lexer.Name {
			n = max(n, len(tok.Value))
		}
	}
}

// validate runs the default rules of gqlparser and intRangeRule on doc and
// returns the first MaxResponseErrors errors (Spec 7.7 "Parser limit",
// "Memory budget", "Request errors"). The rule OverlappingFieldsCanBeMerged
// runs alone, on a document without other errors: it joins the conflicts of
// all pairs of subfields in one message, so with the unknown names that the
// other rules refuse, its messages would have hundreds of megabytes.
func validate(schema *ast.Schema, doc *ast.QueryDocument) gqlerror.List {
	other := rules.NewDefaultRules()
	other.RemoveRule(rules.OverlappingFieldsCanBeMergedRule.Name)
	other.AddRule(intRangeRule.Name, intRangeRule.RuleFunc)
	if errs := firstErrors(schema, doc, other); len(errs) > 0 {
		return errs
	}
	return firstErrors(schema, doc, rules.NewRules(rules.OverlappingFieldsCanBeMergedRule))
}

// firstErrors runs rs on doc. It drops each error after the first
// MaxResponseErrors before its message is made, and it cuts each message at
// MaxMessageBytes: a value of the document is in the message of each
// operation that uses its fragment.
func firstErrors(schema *ast.Schema, doc *ast.QueryDocument, rs *rules.Rules) gqlerror.List {
	n := 0
	short := func(e *gqlerror.Error) {
		if len(e.Message) > MaxMessageBytes {
			e.Message = strings.ToValidUTF8(e.Message[:MaxMessageBytes], "") + "..."
		}
		errcode.Set(e, errcode.ValidationFailed)
	}
	for name, rule := range rs.GetInner() {
		rs.ReplaceRule(name, func(o *validator.Events, add validator.AddErrFunc) {
			rule(o, func(options ...validator.ErrorOption) {
				if n++; n <= MaxResponseErrors {
					add(append(options, short)...)
				}
			})
		})
	}
	return validator.ValidateWithRules(schema, doc, rs)
}

func (s *Server) count(e pkgindex.Endpoint, result string) {
	if s.o.Requests != nil {
		s.o.Requests.WithLabelValues(string(e), result).Inc()
	}
}

// writeResponse writes a GraphqlResponse with the negotiated media type
// (Spec 7.7 "Response media type"; Design choice: M5 Q-30) and the first
// MaxResponseErrors errors (Spec 7.7 "Parser limit"). It has no member
// extensions (Spec 7.7: "GraphqlResponse itself gets no extension field");
// data is absent (nil) when no operation ran. It writes data as gqlgen made
// it, without a copy (Spec 7.7 "Memory budget").
func writeResponse(w http.ResponseWriter, r *http.Request, status int, errs gqlerror.List, data json.RawMessage) {
	errs = errs[:min(len(errs), MaxResponseErrors)]
	var head bytes.Buffer
	head.WriteByte('{')
	if len(errs) > 0 {
		head.WriteString(`"errors":`)
		enc := json.NewEncoder(&head)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(errs); err != nil {
			// The errors hold strings only.
			head.Reset()
			head.WriteString(`{"errors":[{"message":"internal error","extensions":{"code":"` + CodeInternal + `"}}]`)
			status, data = http.StatusOK, nil
		}
		head.Truncate(len(bytes.TrimRight(head.Bytes(), "\n")))
	}
	if data != nil {
		if len(errs) > 0 {
			head.WriteByte(',')
		}
		head.WriteString(`"data":`)
	}
	w.Header().Set("Content-Type", pkgindex.ResponseContentType(r))
	w.WriteHeader(status)
	for _, b := range [][]byte{head.Bytes(), data, []byte("}\n")} {
		if _, err := w.Write(b); err != nil {
			return // the client is gone
		}
	}
}

// timeLimitOrInternal is the GraphQL error of a fault during the operation
// (Spec 7.7 "Faults" and "Time limit"): "time limit" after the end of the
// time limit, else a fixed message; the cause goes to the log.
func (s *Server) timeLimitOrInternal(ctx context.Context, err error) *gqlerror.Error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return internalError("time limit")
	}
	if !errors.Is(err, context.Canceled) {
		s.log.Error("graphql error", "error", strings.TrimSpace(err.Error()))
	}
	return internalError("internal error")
}
