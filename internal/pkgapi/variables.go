package pkgapi

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/99designs/gqlgen/graphql/errcode"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

// checkVariables checks the JSON value of each declared variable against
// the built-in scalar of its type, in lists also each element (Spec 7.7
// "Request errors": a variable that does not coerce gets 400). The rules
// are those of GraphQL input coercion: Int takes an integer number only,
// Float a number only, String a string only and Boolean a boolean only.
// gqlparser (validator.VariableValues) checks the reflect kind of the
// value, and a json.Number has the kind of a string, so it alone would take
// "5" for Int and 12 for String. ID takes a string or an integer, and
// gqlparser checks it. A null value, an absent variable and the other types
// are left to gqlparser. The variables come from decodeRequest (UseNumber),
// so a number is a json.Number.
func checkVariables(op *ast.OperationDefinition, vars map[string]any) *gqlerror.Error {
	for _, d := range op.VariableDefinitions {
		v, ok := vars[d.Variable]
		if !ok {
			continue
		}
		if msg := coerces(d.Type, v); msg != "" {
			e := codedError(errcode.ValidationFailed, fmt.Sprintf("variable $%s: %s", d.Variable, msg))
			e.Path = ast.Path{ast.PathName("variable"), ast.PathName(d.Variable)}
			return e
		}
	}
	return nil
}

// coerces returns "" if the value v coerces to the type t, else the reason.
func coerces(t *ast.Type, v any) string {
	if v == nil {
		return ""
	}
	if t.Elem != nil {
		list, ok := v.([]any)
		if !ok { // a single value coerces to a list of one (GraphQL input coercion)
			return coerces(t.Elem, v)
		}
		for _, e := range list {
			if msg := coerces(t.Elem, e); msg != "" {
				return msg
			}
		}
		return ""
	}
	var ok bool
	switch t.NamedType {
	case "Int":
		n, isNum := v.(json.Number)
		ok = isNum && isInteger(n)
	case "Float":
		_, ok = v.(json.Number)
	case "String":
		_, ok = v.(string)
	case "Boolean":
		_, ok = v.(bool)
	default:
		return ""
	}
	if ok {
		return ""
	}
	return fmt.Sprintf("a %s value does not coerce to %s", jsonKind(v), t.NamedType)
}

// isInteger reports whether a JSON number is written as an integer. The
// range of Int is checked by gqlparser.
func isInteger(n json.Number) bool {
	_, err := strconv.ParseInt(string(n), 10, 64)
	return err == nil
}

// jsonKind names the JSON type of a decoded value for the error message
// (the message holds no value of the request).
func jsonKind(v any) string {
	switch v.(type) {
	case json.Number:
		return "number"
	case string:
		return "string"
	case bool:
		return "boolean"
	case []any:
		return "list"
	case map[string]any:
		return "object"
	default:
		return "JSON"
	}
}
