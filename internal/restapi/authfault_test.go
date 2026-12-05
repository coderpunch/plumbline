package restapi

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// faultKeyStore fails each API key check as a key store whose database is
// not reachable; the error text has driver details.
type faultKeyStore struct{}

const keyStoreFault = "read api_key 0123456789abcdef: failed to connect to `user=plumbline_api database=plumbline`: db.internal:5432"

func (faultKeyStore) CheckKey(context.Context, string, string) (*auth.Principal, error) {
	return nil, errors.New(keyStoreFault)
}

// Spec 7.2 (500 "Any internal fault, for example a database that is not
// reachable"; "plumbline-api writes the full internal error and the
// request ID to its log"), Spec 8.1 (no response contains a database error
// text; 401 only for a credential that Plumbline cannot verify), Spec 10.6
// rule 6: a fault of the authentication step gives 500 internal and one
// log line with the request ID, never the 401 of a bad credential, and it
// does not count as an invalid credential.
func TestAuthenticationFault(t *testing.T) {
	const key = "plb_0123456789abcdef_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	for _, mode := range []string{"strict", "ee"} {
		t.Run(mode, func(t *testing.T) {
			var logs bytes.Buffer
			o := testOptions(nil, testConfig(mode))
			o.Log = slog.New(slog.NewTextHandler(&logs, nil))
			o.Authenticator = &auth.Chain{Keys: faultKeyStore{}}
			w := do(New(o), "GET", "/system/v1/status", "", "Bearer "+key)
			if w.Code != 500 {
				t.Fatalf("status %d; body %s", w.Code, w.Body.String())
			}
			b := decode[errBody](t, w)
			if b.Reason != "Internal Server Error" || b.Message != "internal error" {
				t.Fatalf("body %+v", b)
			}
			if strings.Contains(w.Body.String(), "db.internal") || strings.Contains(w.Body.String(), "plumbline_api") {
				t.Fatalf("the database error is in the response: %s", w.Body.String())
			}
			line := logs.String()
			if strings.Count(line, "\n") != 1 || !strings.Contains(line, "db.internal:5432") || !strings.Contains(line, "requestId=") {
				t.Fatalf("log %q", line)
			}
			if strings.Contains(line, key) || strings.Contains(line, "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA") {
				t.Fatal("the log holds the credential")
			}
			if got := counterOf(t, o.Metrics.API.AuthRequests.WithLabelValues(auth.KindAPIKey, "invalid")); got != 0 {
				t.Fatalf("api-key invalid: %v", got)
			}
		})
	}
}
