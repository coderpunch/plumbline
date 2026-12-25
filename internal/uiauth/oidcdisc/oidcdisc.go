// Package oidcdisc is the OIDC discovery and the key set of an issuer for
// the UI sign-in modes oidc and gateway (Spec 8.5): a lazy go-oidc
// provider (ADR-002) with a background warm-up and a backoff after a
// failure, a JWKS that Plumbline fetches again on an unknown key ID at most
// once each 10 s, and the end_session_endpoint for the sign-out and the CSP
// (Spec 8.7).
//
// A fault of the discovery or of a key fetch is a *FaultError: the caller
// answers the 503 page, never 401, and writes no metric and no audit row
// (Spec 8.1, Spec 8.5; M4 critic C-11).
package oidcdisc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
	"golang.org/x/oauth2"
)

// The initial values of Spec 8.5.
const (
	// RefetchInterval is the shortest time between two JWKS fetches for an
	// unknown key ID ("at most one time each 10 s (initial) for each
	// issuer").
	RefetchInterval = 10 * time.Second
	// MinBackoff and MaxBackoff bound the wait after a failed discovery or
	// a failed first key fetch.
	//
	// Design choice: Spec 8.5 says "tries again with a backoff"; the backoff
	// doubles from 1 s up to 1 min, so a down issuer gets at most one call a
	// minute from each replica and a recovered one works again within a
	// minute.
	MinBackoff = time.Second
	MaxBackoff = time.Minute
	// fetchTimeout bounds one discovery or JWKS call.
	fetchTimeout = 10 * time.Second
	// maxJWKS bounds the JWKS body.
	maxJWKS = 1 << 20
)

// ErrUnavailable is the cause of a FaultError: the issuer did not answer
// the discovery or the key fetch.
var ErrUnavailable = errors.New("oidcdisc: the OIDC issuer is not available")

// FaultError is a fault of the discovery or of a key fetch (Spec 8.1: a
// fault of the check itself; M4 critic C-11). It never holds a token.
type FaultError struct {
	Issuer string
	Err    error
}

func (e *FaultError) Error() string {
	return fmt.Sprintf("oidcdisc: issuer %s: %v", e.Issuer, e.Err)
}

func (e *FaultError) Unwrap() []error { return []error{ErrUnavailable, e.Err} }

// IsFault reports whether err is a fault of the discovery or a key fetch.
func IsFault(err error) bool { return errors.Is(err, ErrUnavailable) }

// Options configure the discovery of one issuer.
type Options struct {
	// Issuer is ui.oidc.issuerUrl or ui.gateway.issuerUrl.
	Issuer string
	// HTTPClient has the client HTTPS options (Spec 11.8.3); never
	// http.DefaultClient in a role.
	HTTPClient *http.Client
	Log        *slog.Logger     // nil: slog.Default()
	Now        func() time.Time // nil: time.Now
}

// Metadata is what Plumbline uses from the discovery document.
type Metadata struct {
	Endpoint oauth2.Endpoint
	// EndSession is end_session_endpoint, or "".
	EndSession string
	// Algs are the values of id_token_signing_alg_values_supported that
	// go-oidc supports, in the order of the document; nil when the
	// document has none (Spec 8.5: then RS256).
	Algs    []string
	jwksURL string
	issuer  string
}

// Discovery is the lazy discovery and the key set of one issuer. It is
// safe for concurrent use.
type Discovery struct {
	o Options

	mu       sync.Mutex // guards the fields below
	meta     *Metadata
	failures int       // consecutive failures of the discovery
	retryAt  time.Time // no discovery call before it
	lastErr  error

	discMu sync.Mutex // one discovery call at a time

	keys *keySet
}

// New returns the discovery of o.Issuer. It makes no call; Warm and the
// first need do.
func New(o Options) *Discovery {
	if o.HTTPClient == nil {
		o.HTTPClient = http.DefaultClient
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	d := &Discovery{o: o}
	d.keys = &keySet{d: d}
	return d
}

// backoff is the wait after n consecutive failures.
func backoff(n int) time.Duration {
	b := MinBackoff
	for i := 1; i < n && b < MaxBackoff; i++ {
		b *= 2
	}
	return min(b, MaxBackoff)
}

// Warm runs the discovery and the first key fetch in the background until
// both work or ctx ends (Spec 8.5: "a background try at the start"). It
// never blocks the start of the role.
func (d *Discovery) Warm(ctx context.Context) {
	go func() {
		for n := 1; ; n++ {
			_, err := d.Metadata(ctx)
			if err == nil {
				err = d.keys.ensure(ctx)
			}
			if err == nil {
				return
			}
			t := time.NewTimer(backoff(n))
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
	}()
}

// Cached returns the metadata of a discovery that worked, without a call.
func (d *Discovery) Cached() (*Metadata, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.meta, d.meta != nil
}

// errStopped is the cause of a FaultError when the caller stopped waiting
// for a call to the issuer at the end of its own context.
var errStopped = errors.New("the caller stopped waiting for the issuer")

// await runs fn on ctx without its cancellation and deadline, and waits
// for its result until ctx ends. A caller whose context ends gets the
// error errStopped at once; fn goes on with its own bound (fetchTimeout)
// and keeps its result for the next caller.
//
// Design choice (M4 round 5, M4R5-SI-1): the deadline of a UI request
// (Spec 7.1: the full response within 30 s) bounds the wait of its
// caller, not the shared call. A call that one short deadline ended would
// count as a failure of the issuer: the backoff, and in the refetch
// interval a fault for every other caller, though the issuer answers.
func await[T any](ctx context.Context, fn func(context.Context) (T, error)) (T, error) {
	if ctx.Done() == nil {
		return fn(ctx)
	}
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := fn(context.WithoutCancel(ctx))
		ch <- result{v, err}
	}()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-ctx.Done():
		select {
		case r := <-ch:
			return r.v, r.err
		default:
		}
		var zero T
		return zero, fmt.Errorf("%w: %w", errStopped, context.Cause(ctx))
	}
}

// Metadata returns the discovery result. It runs the discovery at the
// first need; after a failure it answers a *FaultError without a call
// until the backoff ends. A caller whose ctx ends before the discovery
// answers gets a *FaultError at once (await).
func (d *Discovery) Metadata(ctx context.Context) (*Metadata, error) {
	if m, ok := d.Cached(); ok {
		return m, nil
	}
	m, err := await(ctx, d.metadata)
	if err != nil && !IsFault(err) {
		return nil, &FaultError{Issuer: d.o.Issuer, Err: err}
	}
	return m, err
}

// metadata is Metadata without the wait bound of the caller.
func (d *Discovery) metadata(ctx context.Context) (*Metadata, error) {
	if m, ok := d.Cached(); ok {
		return m, nil
	}
	d.discMu.Lock()
	defer d.discMu.Unlock()
	d.mu.Lock()
	if d.meta != nil {
		m := d.meta
		d.mu.Unlock()
		return m, nil
	}
	if d.o.Now().Before(d.retryAt) {
		err := d.lastErr
		d.mu.Unlock()
		return nil, &FaultError{Issuer: d.o.Issuer, Err: err}
	}
	d.mu.Unlock()

	m, err := d.discover(ctx)
	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		d.failures++
		d.retryAt = d.o.Now().Add(backoff(d.failures))
		d.lastErr = err
		d.o.Log.Warn("the OIDC discovery failed", "issuer", d.o.Issuer, "error", err)
		return nil, &FaultError{Issuer: d.o.Issuer, Err: err}
	}
	d.meta, d.failures, d.lastErr = m, 0, nil
	return m, nil
}

// clientContext is ctx with the HTTP client of the options and the fetch
// timeout. The cancellation and the deadline of the caller do not apply:
// other callers wait for the same call, and a client that went away must
// not count as a failure of the issuer. The caller waits only until its
// own context ends (await).
func (d *Discovery) clientContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
	return gooidc.ClientContext(ctx, d.o.HTTPClient), cancel
}

func (d *Discovery) discover(ctx context.Context) (*Metadata, error) {
	cctx, cancel := d.clientContext(ctx)
	defer cancel()
	p, err := gooidc.NewProvider(cctx, d.o.Issuer)
	if err != nil {
		return nil, redact(err)
	}
	var extra struct {
		JWKS       string   `json:"jwks_uri"`
		EndSession string   `json:"end_session_endpoint"`
		Algs       []string `json:"id_token_signing_alg_values_supported"`
	}
	if err := p.Claims(&extra); err != nil {
		return nil, err
	}
	if extra.JWKS == "" {
		return nil, errors.New("the discovery document has no jwks_uri")
	}
	m := &Metadata{Endpoint: p.Endpoint(), jwksURL: extra.JWKS, issuer: d.o.Issuer}
	if u, err := url.Parse(extra.EndSession); err == nil && extra.EndSession != "" && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
		m.EndSession = extra.EndSession
	}
	for _, a := range extra.Algs {
		if slices.Contains(SupportedAlgs, a) && !slices.Contains(m.Algs, a) {
			m.Algs = append(m.Algs, a)
		}
	}
	return m, nil
}

// SupportedAlgs are the asymmetric algorithms that the verifiers accept.
// "none" and the HMAC algorithms are never in the list (Spec 8.5,
// ST-05).
var SupportedAlgs = []string{
	gooidc.RS256, gooidc.RS384, gooidc.RS512, gooidc.ES256, gooidc.ES384, gooidc.ES512,
	gooidc.PS256, gooidc.PS384, gooidc.PS512, gooidc.EdDSA,
}

// redact drops the URL of a transport error; the issuer is in the
// FaultError already, and no token is ever in a discovery URL.
func redact(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}

// EndSessionOrigin returns the origin (scheme://host[:port]) of the
// end_session_endpoint of a discovery that worked (Spec 8.7 CSP
// form-action). It makes no call.
func (d *Discovery) EndSessionOrigin() (string, bool) {
	m, ok := d.Cached()
	if !ok || m.EndSession == "" {
		return "", false
	}
	u, err := url.Parse(m.EndSession)
	if err != nil {
		return "", false
	}
	return u.Scheme + "://" + u.Host, true
}

// faultKey carries the fault holder of one Verify call to the key set.
type faultKey struct{}

type faultHolder struct{ err error }

// Verify checks raw with go-oidc against the key set of the issuer and
// the config c (signature, algorithm, issuer, audience and, unless
// c.SkipExpiryCheck, the expiry). A fault of the discovery or of a key
// fetch gives a *FaultError; any other failure is an error for a token
// that is not valid.
func (d *Discovery) Verify(ctx context.Context, raw string, c gooidc.Config) (*gooidc.IDToken, error) {
	m, err := d.Metadata(ctx)
	if err != nil {
		return nil, err
	}
	if len(c.SupportedSigningAlgs) == 0 {
		c.SupportedSigningAlgs = []string{gooidc.RS256}
	}
	h := &faultHolder{}
	t, err := gooidc.NewVerifier(m.issuer, d.keys, &c).Verify(context.WithValue(ctx, faultKey{}, h), raw)
	if h.err != nil {
		return nil, h.err
	}
	return t, err
}

// keySet is the oidc.KeySet of the issuer (Spec 8.5): it fetches the JWKS
// at the first need and again for a key ID that it does not have, at most
// once each RefetchInterval. A token with an unknown key ID fails in that
// interval after a fetch that worked, and is a fault after a fetch that
// failed (Spec 8.1).
type keySet struct {
	d *Discovery

	mu        sync.Mutex
	keys      []jose.JSONWebKey
	fetchedAt time.Time // the last fetch that worked
	triedAt   time.Time // the last fetch, also a failed one
	failures  int       // consecutive failures while no key set is cached
	gen       int       // the number of fetches
	lastErr   error     // the error of the last fetch

	fetchMu sync.Mutex // one fetch at a time
}

var _ gooidc.KeySet = (*keySet)(nil)

// errNoKey is the error for a token whose key the key set does not have.
var errNoKey = errors.New("oidcdisc: no key of the JWKS verifies the token")

// VerifySignature implements oidc.KeySet. go-oidc has checked the
// algorithm against the allowed list before it calls it.
func (k *keySet) VerifySignature(ctx context.Context, raw string) ([]byte, error) {
	jws, err := jose.ParseSigned(raw, toJose(SupportedAlgs))
	if err != nil {
		return nil, fmt.Errorf("oidcdisc: malformed token: %w", err)
	}
	if len(jws.Signatures) != 1 {
		return nil, errors.New("oidcdisc: the token needs exactly one signature")
	}
	kid := jws.Signatures[0].Header.KeyID
	keys, err := await(ctx, k.current)
	if err != nil {
		return nil, k.fault(ctx, err)
	}
	if p, ok := verifyWith(jws, keys, kid); ok {
		return p, nil
	}
	if kid != "" && hasKid(keys, kid) {
		// The key is known and the signature is wrong: no fetch.
		return nil, errNoKey
	}
	re, err := await(ctx, k.refetch)
	if err != nil {
		return nil, k.fault(ctx, err)
	}
	if !re.fetched {
		return nil, errNoKey
	}
	if p, ok := verifyWith(jws, re.keys, kid); ok {
		return p, nil
	}
	return nil, errNoKey
}

// fault records err in the holder of the Verify call and returns it.
func (k *keySet) fault(ctx context.Context, err error) error {
	fe := &FaultError{Issuer: k.d.o.Issuer, Err: err}
	if h, ok := ctx.Value(faultKey{}).(*faultHolder); ok {
		h.err = fe
	}
	return fe
}

func toJose(algs []string) []jose.SignatureAlgorithm {
	out := make([]jose.SignatureAlgorithm, len(algs))
	for i, a := range algs {
		out[i] = jose.SignatureAlgorithm(a)
	}
	return out
}

func hasKid(keys []jose.JSONWebKey, kid string) bool {
	return slices.ContainsFunc(keys, func(k jose.JSONWebKey) bool { return k.KeyID == kid })
}

// verifyWith tries the keys with the key ID kid, or every key for a token
// without a key ID.
func verifyWith(jws *jose.JSONWebSignature, keys []jose.JSONWebKey, kid string) ([]byte, bool) {
	for _, key := range keys {
		if kid != "" && key.KeyID != kid {
			continue
		}
		if key.Use != "" && key.Use != "sig" {
			continue
		}
		if p, err := jws.Verify(&key); err == nil {
			return p, true
		}
	}
	return nil, false
}

// ensure fetches the first key set if there is none.
func (k *keySet) ensure(ctx context.Context) error {
	_, err := k.current(ctx)
	return err
}

// current returns the cached keys, and fetches them if there are none yet
// (with the backoff of the discovery after a failure).
func (k *keySet) current(ctx context.Context) ([]jose.JSONWebKey, error) {
	k.mu.Lock()
	if !k.fetchedAt.IsZero() {
		keys := k.keys
		k.mu.Unlock()
		return keys, nil
	}
	k.mu.Unlock()
	k.fetchMu.Lock()
	defer k.fetchMu.Unlock()
	k.mu.Lock()
	if !k.fetchedAt.IsZero() {
		keys := k.keys
		k.mu.Unlock()
		return keys, nil
	}
	if k.failures > 0 && k.d.o.Now().Before(k.triedAt.Add(backoff(k.failures))) {
		k.mu.Unlock()
		return nil, errors.New("the last JWKS fetch failed; waiting for the backoff")
	}
	k.mu.Unlock()
	keys, err := k.fetch(ctx)
	k.mu.Lock()
	defer k.mu.Unlock()
	if err != nil {
		k.failures++
		return nil, err
	}
	k.failures = 0
	return keys, nil
}

// refetched is the result of refetch.
type refetched struct {
	keys    []jose.JSONWebKey
	fetched bool
}

// refetch fetches the key set again unless a fetch ran within the
// interval. fetched is false when the interval forbids the fetch; err is
// then the error of the last fetch (Spec 8.1). Callers that wait for a
// running fetch use its result.
func (k *keySet) refetch(ctx context.Context) (refetched, error) {
	k.mu.Lock()
	gen := k.gen
	k.mu.Unlock()
	k.fetchMu.Lock()
	defer k.fetchMu.Unlock()
	k.mu.Lock()
	if k.gen != gen {
		// Another caller fetched while this one waited.
		keys, err := k.keys, k.lastErr
		k.mu.Unlock()
		return refetched{keys, err == nil}, err
	}
	if !k.triedAt.IsZero() && k.d.o.Now().Sub(k.triedAt) < RefetchInterval {
		// Spec 8.1: when the last fetch failed, the key set that Plumbline
		// cannot get stays a fault in the interval, not an invalid token.
		keys, err := k.keys, k.lastErr
		k.mu.Unlock()
		return refetched{keys, false}, err
	}
	k.mu.Unlock()
	keys, err := k.fetch(ctx)
	if err != nil {
		return refetched{}, err
	}
	return refetched{keys, true}, nil
}

// fetch fetches the key set; it needs k.fetchMu. A failed fetch keeps the
// old key set.
func (k *keySet) fetch(ctx context.Context) ([]jose.JSONWebKey, error) {
	keys, err := k.get(ctx)
	k.mu.Lock()
	defer k.mu.Unlock()
	k.gen++
	k.triedAt, k.lastErr = k.d.o.Now(), err
	if err != nil {
		return nil, err
	}
	k.keys, k.fetchedAt = keys, k.triedAt
	return keys, nil
}

// get calls jwks_uri and returns the public signature keys.
func (k *keySet) get(ctx context.Context) ([]jose.JSONWebKey, error) {
	m, err := k.d.Metadata(ctx)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, m.jwksURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := k.d.o.HTTPClient.Do(req)
	if err != nil {
		return nil, redact(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the JWKS answered %d", resp.StatusCode)
	}
	var set jose.JSONWebKeySet
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJWKS)).Decode(&set); err != nil {
		return nil, fmt.Errorf("the JWKS does not decode: %w", err)
	}
	keys := make([]jose.JSONWebKey, 0, len(set.Keys))
	for _, key := range set.Keys {
		if key.Valid() && key.IsPublic() {
			keys = append(keys, key)
		}
	}
	return keys, nil
}
