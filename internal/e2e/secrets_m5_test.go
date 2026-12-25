package e2e

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/roles"
	"github.com/coderpunch/plumbline/internal/testfake/mend"
)

// it10KafkaPassword is the SASL password of the sink kafka in the M5 part
// of IT-10 (a file:// value, Spec 7.9).
const it10KafkaPassword = "kafka-sasl-e2e-0123456789abcdefghijklmn"

// TestCredentialLeakScanM5 is the M5 part of IT-10 (FR-EXEC-009,
// NFR-SEC-006, NFR-SEC-007; Spec 6.12, Spec 7.9): the fleet has the Merge
// Confidence key in use (one lookup through depot-http), the HMAC key of
// the sink http in use (the receiver checks each signature) and the SASL
// password file of the sink kafka in use (the broker does not answer, so
// the sink retries). A job prints the secrets of M1. The scan of
// TestCredentialLeakScan also looks for the three new values and finds
// none of them; the job Secret has none of them either.
func TestCredentialLeakScanM5(t *testing.T) {
	t.Parallel()
	rec := newEventReceiver(t)
	pw := filepath.Join(t.TempDir(), "kafka-password")
	if err := os.WriteFile(pw, []byte(it10KafkaPassword+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	yaml := apiYAML + fmt.Sprintf(`events:
  sinks: [http, kafka]
  http:
    url: %s/events
  kafka:
    producerGlobalConfig:
      metadata.broker.list: 127.0.0.1:1
      security.protocol: sasl_plaintext
      sasl.mechanisms: PLAIN
      sasl.username: plumbline
      sasl.password: file://%s
`, rec.srv.URL, pw)
	fake := mend.New("/")
	d := newDepotFleet(t, depotOptions{
		fleetOptions: fleetOptions{YAML: yaml, Tenant: "mergeConfidence: true\n", Pool: "depot:\n  mergeConfidence: true\n"},
		HTTP:         true, Mend: fake, MCKey: mcKeyE2E,
	})
	hmacFile := filepath.Join(t.TempDir(), "events-hmac")
	if err := os.WriteFile(hmacFile, []byte(eventsHMACKey), 0o600); err != nil {
		t.Fatal(err)
	}
	d.env["PLUMBLINE_EVENTS_HTTP_HMAC_SECRET_FILE"] = hmacFile
	seam := func(dp *roles.Deps) { dp.DepotDial = d.dial }
	d.start("controller-0", config.RoleController, seam)
	api := d.start("api-0", config.RoleAPI, func(dp *roles.Deps) { dp.DepotDial, dp.HTTPClient = d.dial, rec.srv.Client() })
	hook := d.start("webhook-0", config.RoleWebhook, nil)
	d.sim.setJobAPI(api.addr("job-api"))
	d.waitPoolCheck()

	if r, _ := d.mcGet(0, http.MethodGet, "/mc/api/mc/json/npm/lodash/4.17.20/4.17.21", nil); r.StatusCode != 200 {
		t.Fatalf("Merge Confidence lookup: %d", r.StatusCode)
	}
	s := script{Stdout: printAll, DebugLog: append(append([]string{}, printAll...),
		`{"level":30,"msg":"Repository finished","result":"done","status":"activated","durationMs":5}`)}
	id, run := d.pushJob(hook, repoAppID, repoApp, "it10m5-a", s)
	if h := d.historyOf(id, 90*time.Second); h.Outcome != "success" {
		t.Fatalf("job: outcome %s", h.Outcome)
	}
	eventually(t, 60*time.Second, "events at the receiver", func() bool { return rec.hasType("job.finished") })
	eventually(t, 60*time.Second, "kafka sink errors", func() bool {
		return sinkErrors(api.metrics(t), "kafka") > 0
	})

	secrets := d.fleetSecrets()
	delete(secrets, "Valkey admin password") // the depot fleet uses the password of its kvtest server
	secrets["Valkey admin password"] = d.kv.AdminPassword
	secrets["Mend key"] = mcKeyE2E
	secrets["events HMAC key"] = eventsHMACKey
	secrets["Kafka SASL password"] = it10KafkaPassword
	for k, v := range jobSecrets(run) {
		if v != "" { // the fleet has no preset repository: no preset token
			secrets[k] = v
		}
	}
	for _, v := range []string{mcKeyE2E, eventsHMACKey, it10KafkaPassword} {
		if strings.Contains(string(run.Secret.ConfigJSON)+run.Secret.Env, v) {
			t.Errorf("IT-10: the job Secret holds a sink or Mend credential")
		}
	}
	d.scanLeaks(secrets, []string{id})
}
