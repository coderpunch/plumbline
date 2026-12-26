//go:build cluster

package cluster

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// et19Runbook is the manual purge of Spec 10.10.16 step 2, verbatim, with
// DOMAIN_ID and CA_FILE replaced by the test. The shell function kubectl adds
// the context of H3X_KUBE_CONTEXT.
const et19Runbook = `kubectl -n plumbline-system get secret plumbline-depot-kv-admin -o jsonpath='{.data.admin-password}' \
  | base64 -d \
  | kubectl -n plumbline exec -i deploy/depot-kv -- sh -c '
      read -r VALKEYCLI_AUTH; export VALKEYCLI_AUTH
      valkey-cli --tls --cacert CA_FILE --user plumbline-admin EVAL "
        local cursor, n = 0, 0
        repeat
          local page = redis.call([[SCAN]], cursor, [[MATCH]], ARGV[1], [[COUNT]], 1)
          cursor = page[1]
          for _, key in ipairs(page[2]) do n = n + redis.call([[UNLINK]], key) end
        until cursor == [[0]]
        return n" 0 "plb:DOMAIN_ID:*"'`

// valkeyCLI runs valkey-cli in the depot-kv Pod as user with the password on
// stdin, given to valkey-cli through VALKEYCLI_AUTH (Spec 10.10.16). The
// password is never on a command line and never logged.
func (k kube) valkeyCLI(t *testing.T, user string, password []byte, args ...string) string {
	t.Helper()
	script := `read -r VALKEYCLI_AUTH; export VALKEYCLI_AUTH; exec valkey-cli --tls --cacert ` + depotKVCAFile +
		` --user "$0" "$@"`
	cmd := append([]string{"-n", appsNS, "exec", "-i", "deploy/depot-kv", "--", "sh", "-c", script, user}, args...)
	out, err := k.run(append(append([]byte{}, password...), '\n'), cmd...)
	if err != nil {
		t.Fatalf("valkey-cli as %s %s: %v", user, args[0], err)
	}
	return strings.TrimSpace(out)
}

func randomHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// TestET19ManualKVPurge runs the manual depot-kv purge of Spec 10.10.16 on
// h3xinfra with a test prefix (ET-19, FR-DEPOT-001). The admin password goes
// from the Secret plumbline-depot-kv-admin into VALKEYCLI_AUTH: it must not
// be on a command line or in a shell history, and only the keys of the
// prefix plb:<test domain>: may go.
//
// Design choice: the admin user cannot write keys (Spec 6.2: no SET). The
// test makes a temporary ACL user plb-et19-<random> (not a plb-job-* name,
// so the controller reconcile of Spec 6.3 leaves it alone) for the keys of
// the test prefix and of a control prefix plb:<test domain>x:, and deletes
// the user and the control key at the end.
func TestET19ManualKVPurge(t *testing.T) {
	k := newKube(t)
	domain := getenvDefault(envET19Domain, "et19-"+randomHex(t, 4))
	admin := k.secretValue(t, systemNS, depotKVAdminSecret, "admin-password")
	const adminUser = "plumbline-admin"

	user := "plb-et19-" + randomHex(t, 4)
	password := []byte(randomHex(t, 32))
	hash := sha256.Sum256(password)
	purged := []string{"plb:" + domain + ":a", "plb:" + domain + ":datasource-npm-x", "plb:" + domain + ":b:c"}
	control := "plb:" + domain + "x:keep" // shares the text prefix, not the prefix with ':'

	if out := k.valkeyCLI(t, adminUser, admin, "ACL", "SETUSER", user, "on", "resetpass", "#"+hex.EncodeToString(hash[:]),
		"resetkeys", "~plb:"+domain+":*", "~plb:"+domain+"x:*", "resetchannels", "-@all", "+set", "+exists", "+ping"); out != "OK" {
		t.Fatalf("ACL SETUSER %s: %q", user, out)
	}
	t.Cleanup(func() {
		k.valkeyCLI(t, adminUser, admin, "UNLINK", control)
		k.valkeyCLI(t, adminUser, admin, "ACL", "DELUSER", user)
	})
	for _, key := range append(append([]string{}, purged...), control) {
		if out := k.valkeyCLI(t, user, password, "SET", key, "et19"); out != "OK" {
			t.Fatalf("SET %s: %q", key, out)
		}
	}

	script := strings.NewReplacer("DOMAIN_ID", domain, "CA_FILE", depotKVCAFile).Replace(et19Runbook)
	if bytes.Contains([]byte(script), admin) {
		t.Fatal("the runbook command holds the admin password")
	}
	// bash -c is not interactive: it writes no history. kubectl is a function
	// with the context of the test.
	cmd := exec.Command("bash", "-c", `set -eo pipefail
kubectl() { command kubectl --context "$H3X_ET19_CONTEXT" "$@"; }
`+script)
	cmd.Env = append(os.Environ(), "H3X_ET19_CONTEXT="+k.context, "HISTFILE=/dev/null")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("the runbook command failed: %v: %s", err, strings.TrimSpace(stderr.String()))
	}

	for _, key := range purged {
		if out := k.valkeyCLI(t, user, password, "EXISTS", key); out != "0" {
			t.Errorf("key %s of the prefix plb:%s: is still there after the purge", key, domain)
		}
	}
	if out := k.valkeyCLI(t, user, password, "EXISTS", control); out != "1" {
		t.Errorf("key %s outside the prefix went away", control)
	}

	// No shell or valkey-cli history in the depot-kv Pod holds the password.
	hist, err := k.run(nil, "-n", appsNS, "exec", "deploy/depot-kv", "--", "sh", "-c",
		`for f in "$HOME/.valkeycli_history" "$HOME/.ash_history" "$HOME/.sh_history" "$HOME/.bash_history" /root/.valkeycli_history /data/.valkeycli_history; do [ -f "$f" ] && cat "$f"; done; true`)
	if err != nil {
		t.Fatalf("history files of the depot-kv Pod: %v", err)
	}
	if bytes.Contains([]byte(hist), admin) {
		t.Error("a history file in the depot-kv Pod holds the admin password")
	}
	if !t.Failed() {
		t.Logf("ET-19 record: prefix plb:%s: purged (%d keys), the control key stayed, no password on a command line or in a history file", domain, len(purged))
	}
}
