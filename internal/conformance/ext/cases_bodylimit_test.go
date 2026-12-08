package ext

import (
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/conformance/harness"
	"github.com/coderpunch/plumbline/internal/restapi"
)

// bodyLimitCases: Spec 7.1 "HTTP server limits" (all request bodies on port
// 8080, the extension API included) and Spec 7.2 body-too-large: a body
// above the limit gets 400 with plumblineCode body-too-large on each of the
// 14 extension operations, also on an operation without a request body, in
// the strict shape of the extension API; the contract file documents the
// 400 (Spec 7.4; M3 review finding F1).
func (s *suite) bodyLimitCases(t *testing.T) {
	big := `{"pad":"` + strings.Repeat("x", int(restapi.BodyLimit)) + `"}`
	for _, op := range extOperations {
		rq, handler := s.success(t, op)
		rq = withExpect(rq, 400, false)
		rq.Body = big
		w := s.do(t, handler, s.creds().sec, rq)
		if !contains(w, `"plumblineCode":"body-too-large"`) {
			t.Errorf("%s: %s, want body-too-large (Spec 7.1)", op, harness.Truncate(w.Body.String()))
		}
	}
}
