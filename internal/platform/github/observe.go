package github

import (
	"net/http"
	"strconv"
	"strings"
)

// CodeError is the code value of a call that got no answer (a network
// error or a cancelled context).
//
// Design choice: Spec 10.4.2 gives the label code of
// plumbline_github_requests_total but no value for a call without an
// answer; "error" is the value of plumbline_kube_requests_total for the
// same case.
const CodeError = "error"

// EndpointOther is the endpoint value of a path that is not in routes.
const EndpointOther = "other"

// routes are the route templates of the calls of the controller client
// (Spec 4.1.2 table, Spec 10.4.2: "endpoint is the route template"). The
// names in braces are the parameter names of the GitHub REST documentation.
// A fixed list keeps the label values a closed set (Spec 10.4.1).
var routes = []string{
	"/app",
	"/app/installations",
	"/app/installations/{installation_id}/access_tokens",
	"/app/hook/deliveries",
	"/app/hook/deliveries/{delivery_id}/attempts",
	"/installation/repositories",
	"/installation/token",
	"/rate_limit",
	"/repos/{owner}/{repo}/installation",
	"/users/{username}",
}

// routeOf returns the route template of an API path without the path of the
// endpoint (for GHES "/api/v3") and without the query, or EndpointOther.
func routeOf(path string) string {
	segs := strings.Split(strings.Trim(path, "/"), "/")
	for _, r := range routes {
		rs := strings.Split(strings.Trim(r, "/"), "/")
		if len(rs) != len(segs) {
			continue
		}
		match := true
		for i, s := range rs {
			param := strings.HasPrefix(s, "{") && segs[i] != ""
			if s != segs[i] && !param {
				match = false
				break
			}
		}
		if match {
			return r
		}
	}
	return EndpointOther
}

// observed is the transport of the client with the hook Options.Observe:
// it gives each HTTP attempt to the hook, also each retry of
// httpx.DoWithRetry, because each attempt is one call to the GitHub API
// (plumbline_github_requests_total, Spec 10.4.2, D-7).
type observed struct {
	base    http.RoundTripper
	prefix  string // the path of the endpoint without the "/" at the end
	observe func(endpoint, code string)
}

func (o *observed) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := o.base.RoundTrip(req)
	code := CodeError
	if err == nil {
		code = strconv.Itoa(resp.StatusCode)
	}
	o.observe(routeOf(strings.TrimPrefix(req.URL.Path, o.prefix)), code)
	return resp, err
}

// observedClient returns a copy of hc whose transport calls observe, or hc
// itself when observe is nil. The copy leaves hc unchanged, because the
// role can share hc with other clients (the registry check).
func observedClient(hc *http.Client, prefix string, observe func(endpoint, code string)) *http.Client {
	if observe == nil {
		return hc
	}
	base := hc.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	c := *hc
	c.Transport = &observed{base: base, prefix: prefix, observe: observe}
	return &c
}
