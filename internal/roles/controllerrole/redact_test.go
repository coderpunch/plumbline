package controllerrole

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/roles/rolebase"
)

// TestRedactHookComponentLog: Spec 10.6 rule 5 ("Known secrets are the
// secret files of the role and the job secrets that the controller made")
// and Spec 9.3 (a rotated host-rule token reaches the next job without a
// restart). The lifecycle gives each line of a job's redact key to the hook
// at each start (internal/lifecycle TestRedactHookRotatedTenantSecret); the
// hook adds it to the component-log writer, so a later log line with the
// rotated value shows only the redaction text.
func TestRedactHookComponentLog(t *testing.T) {
	var out bytes.Buffer
	w := rolebase.NewRedactWriter(&out, "ghp_rotated_token_old_0001")
	hook, err := redactHook(config.Defaults(), w)
	if err != nil || hook == nil {
		t.Fatalf("redactHook: %v, nil %v", err, hook == nil)
	}
	const rotated = "ghp_rotated_token_new_0002"
	hook([]byte(rotated))
	log := slog.New(slog.NewJSONHandler(w, nil))
	log.Error("lifecycle: a host rule", "rule", `{"matchHost":"ghcr.io","password":"`+rotated+`"}`)
	if strings.Contains(out.String(), rotated) || !strings.Contains(out.String(), rolebase.Redacted) {
		t.Errorf("the component log shows the rotated value: %s", out.String())
	}
	if h, err := redactHook(config.Defaults(), nil); h != nil || err != nil {
		t.Errorf("without a writer: hook %v, err %v", h != nil, err)
	}
}
