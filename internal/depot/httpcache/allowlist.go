package httpcache

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/pathglob"
)

// NegativeTTL is the life of a negative entry: a stored 404 or 410 (Spec 6.5
// "Negative entries", FR-DEPOT-010).
const NegativeTTL = 5 * time.Minute

// ClassTTL is one row of the class table of Spec 6.5 "L2: depot-http
// classes".
type ClassTTL struct {
	// Stored is false for pass: depot-http forwards and does not store.
	Stored bool
	// Fresh is the fresh time after a store or a revalidation.
	Fresh time.Duration
	// StaleIfError is added to the fresh time: the stale-if-error time of an
	// entry is its fresh time plus this value (Spec 6.5, ADR-036).
	StaleIfError time.Duration
	// Negatives is true when the class stores 404 and 410 for NegativeTTL.
	Negatives bool
}

// ClassTTLs is the class table of Spec 6.5:
//
//	class      fresh    stale-if-error  404 and 410
//	immutable  30 days  30 days         5 min
//	index      5 min    1 hour          5 min
//	osv        1 hour   23 hours        not stored
//	pass       not stored
//	metadata   5 min    1 hour          5 min (Phase 2 only; Design choice: M2 Q-31, a normal class)
var ClassTTLs = map[Class]ClassTTL{
	ClassImmutable: {Stored: true, Fresh: 30 * 24 * time.Hour, StaleIfError: 30 * 24 * time.Hour, Negatives: true},
	ClassIndex:     {Stored: true, Fresh: 5 * time.Minute, StaleIfError: time.Hour, Negatives: true},
	ClassOSV:       {Stored: true, Fresh: time.Hour, StaleIfError: 23 * time.Hour},
	ClassPass:      {},
	ClassMetadata:  {Stored: true, Fresh: 5 * time.Minute, StaleIfError: time.Hour, Negatives: true},
}

// rule is one compiled entry of depot.http.hosts[].rules.
type rule struct {
	m     pathglob.Matcher
	class Class
}

// HostEntry is one compiled entry of the allowlist (Spec 6.6 "Allowlist").
type HostEntry struct {
	Host      string
	rules     []rule
	otherPass bool
	redirect  map[string]bool
	Budget    config.Budget
}

// Classify returns the class of the escaped path: the class of the first
// rule that matches, else pass for otherPaths: pass. ok is false when no
// rule matches and the entry has otherPaths: refuse (403 path-not-allowed).
func (e *HostEntry) Classify(escapedPath string) (c Class, ok bool) {
	for _, r := range e.rules {
		if r.m.Match(escapedPath) {
			return r.class, true
		}
	}
	if e.otherPass {
		return ClassPass, true
	}
	return "", false
}

// RedirectAllowed reports whether a redirect may go to u: the scheme is
// https and the host is the host of the entry or one of its redirectTargets
// (Spec 6.6 "Redirects").
//
// Design choice: the target has no user information and no port other than
// 443; the upstream port is always 443 (Spec 6.6 "Listeners and paths").
func (e *HostEntry) RedirectAllowed(u *url.URL) bool {
	if !strings.EqualFold(u.Scheme, "https") || u.User != nil {
		return false
	}
	if p := u.Port(); p != "" && p != "443" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == e.Host || e.redirect[h]
}

// Allowlist is the compiled depot.http.hosts (Spec 6.6).
type Allowlist struct {
	hosts map[string]*HostEntry
	order []string
}

// NewAllowlist compiles depot.http.hosts. A host without budget gets
// defaultBudget (Spec 6.6 "Per-host budgets": concurrency 16 and no rate
// limit, the default of depot.http.defaultBudget). The start check CHK-23
// already refused a bad host or path, so an error here is a bug of the
// caller.
func NewAllowlist(hosts []config.DepotHost, defaultBudget config.Budget) (*Allowlist, error) {
	a := &Allowlist{hosts: map[string]*HostEntry{}}
	for i, h := range hosts {
		if !ValidHost(h.Host) {
			return nil, fmt.Errorf("depot.http.hosts[%d].host %q is not a lowercase DNS name (CHK-23)", i, h.Host)
		}
		if _, dup := a.hosts[h.Host]; dup {
			return nil, fmt.Errorf("depot.http.hosts[%d].host %q is listed twice", i, h.Host)
		}
		e := &HostEntry{Host: h.Host, otherPass: h.OtherPaths == "pass", redirect: map[string]bool{}, Budget: defaultBudget}
		if h.Budget != nil {
			e.Budget = *h.Budget
		}
		for j, r := range h.Rules {
			m, err := pathglob.Compile(r.Path)
			if err != nil {
				return nil, fmt.Errorf("depot.http.hosts[%d].rules[%d]: %w (CHK-23)", i, j, err)
			}
			c := Class(r.Class)
			if _, ok := ClassTTLs[c]; !ok {
				return nil, fmt.Errorf("depot.http.hosts[%d].rules[%d]: unknown class %q", i, j, r.Class)
			}
			e.rules = append(e.rules, rule{m: m, class: c})
		}
		for _, t := range h.RedirectTargets {
			e.redirect[strings.ToLower(t)] = true
		}
		a.hosts[h.Host] = e
		a.order = append(a.order, h.Host)
	}
	return a, nil
}

// Lookup returns the entry of host, or nil when the host is not on the
// allowlist.
func (a *Allowlist) Lookup(host string) *HostEntry { return a.hosts[host] }

// Hosts returns the hosts of the allowlist in the order of the setting.
func (a *Allowlist) Hosts() []string { return append([]string(nil), a.order...) }

// dnsNameRe is a lowercase DNS name without a port (Spec 6.6: "<host> must
// be a lowercase DNS name on the allowlist").
var dnsNameRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*$`)

// ValidHost reports whether s is a lowercase DNS name with no port, no user
// information and no IP address (Spec 6.6).
func ValidHost(s string) bool {
	return len(s) <= 253 && dnsNameRe.MatchString(s) && net.ParseIP(s) == nil
}

// keyPrefix is the start of each L2 key (Spec 6.4).
const keyPrefix = "v1:pub:GET:"

// Key returns the L2 key of Spec 6.4: v1:pub:GET:<normalizedUrl>:<varyHash>.
// HEAD uses the GET entry.
func Key(normalizedURL, varyHash string) string {
	return keyPrefix + normalizedURL + ":" + varyHash
}

// VaryHash is the hex SHA-256 of the values of the forwarded request headers
// that the response Vary names (Spec 6.4). depot-http forwards only Accept,
// so the value is the hash of the Accept value.
func VaryHash(accept string) string {
	s := sha256.Sum256([]byte(accept))
	return hex.EncodeToString(s[:])
}

// varyOf reads the response Vary: accept is true when it names Accept, star
// is true for Vary: *.
func varyOf(h http.Header) (accept, star bool) {
	for _, v := range h.Values("Vary") {
		for f := range strings.SplitSeq(v, ",") {
			switch f = strings.TrimSpace(f); {
			case f == "*":
				star = true
			case strings.EqualFold(f, "Accept"):
				accept = true
			}
		}
	}
	return accept, star
}

// NormalizeURL returns the normalizedUrl of Spec 6.4 for the purge body
// (Spec 6.6 "Admin API and deletion"): an absolute https URL with a host,
// without user information and without a fragment. The scheme and the host
// become lowercase, the default port goes, and the path and the query stay
// byte for byte. It also returns the host.
func NormalizeURL(raw string) (normalized, host string, err error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("the url does not parse")
	}
	switch {
	case !strings.EqualFold(u.Scheme, "https"):
		return "", "", fmt.Errorf("the url must use https")
	case u.Host == "":
		return "", "", fmt.Errorf("the url must have a host")
	case u.User != nil:
		return "", "", fmt.Errorf("the url must not have user information")
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return "", "", fmt.Errorf("the url must not have a fragment")
	}
	host = strings.ToLower(u.Hostname())
	authority := host
	if p := u.Port(); p != "" && p != "443" {
		authority = net.JoinHostPort(host, p)
	}
	// The rest after "scheme://authority", byte for byte.
	rest := raw[strings.Index(raw, "://")+3:]
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		rest = rest[i:]
	} else {
		rest = ""
	}
	if rest == "" || rest[0] == '?' {
		rest = "/" + rest
	}
	return "https://" + authority + rest, host, nil
}

// hostOfURL returns the host of a normalizedUrl ("https://<host>/...").
func hostOfURL(u string) string {
	s := strings.TrimPrefix(u, "https://")
	if i := strings.IndexAny(s, "/?"); i >= 0 {
		s = s[:i]
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		return h
	}
	return s
}
