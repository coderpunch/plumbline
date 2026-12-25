package oidcdisc

import (
	"errors"
	"time"
)

// Subject is the ui_session.subject of the modes oidc and gateway (Spec
// 8.5 "Sessions"): oidc:<iss>#<sub>.
func Subject(iss, sub string) string { return "oidc:" + iss + "#" + sub }

// Groups reads the groups claim (Spec 8.5 "Group map"): an array of
// strings or one string. A value of another type gives no group, and an
// array element that is not a string is left out. Plumbline removes no
// path prefix. The result is never nil.
func Groups(claims map[string]any, claim string) []string {
	out := []string{}
	switch v := claims[claim].(type) {
	case string:
		out = append(out, v)
	case []any:
		for _, e := range v {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

// String returns the claim name as a string, or "" for another type.
func String(claims map[string]any, name string) string {
	s, _ := claims[name].(string)
	return s
}

// CheckTimes checks exp (required) and nbf (if present) of the claims at
// now with the clock skew (Spec 8.5: mode gateway with ui.gateway.clockSkew;
// mode oidc with no skew). go-oidc checks only the signature, the
// algorithm, the issuer and the audience, because its nbf rule has a fixed
// leeway of 5 minutes (Design choice: M4 Q-9).
func CheckTimes(claims map[string]any, now time.Time, skew time.Duration) error {
	exp, ok := numericDate(claims, "exp")
	if !ok {
		return errors.New("no exp")
	}
	if now.After(exp.Add(skew)) {
		return errors.New("expired")
	}
	if _, has := claims["nbf"]; has {
		nbf, ok := numericDate(claims, "nbf")
		if !ok {
			return errors.New("nbf is not a number")
		}
		if now.Before(nbf.Add(-skew)) {
			return errors.New("not yet valid")
		}
	}
	return nil
}

// numericDate reads a NumericDate claim (RFC 7519 Section 2) in seconds.
func numericDate(claims map[string]any, name string) (time.Time, bool) {
	f, ok := claims[name].(float64)
	if !ok {
		return time.Time{}, false
	}
	sec := int64(f)
	return time.Unix(sec, int64((f-float64(sec))*1e9)), true
}
