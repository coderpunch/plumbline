package rolebase

import (
	"bytes"
	"encoding/base64"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
)

// loadKafkaAPI loads an api role configuration with the sink kafka: a SASL
// password from a file://, a client.id as base64://, a CA path and a plain
// broker list.
func loadKafkaAPI(t *testing.T) *config.Config {
	t.Helper()
	files := map[string]string{
		"/etc/plumbline/config.yaml": "schemaVersion: 1\ngithub: {appId: 1}\nevents:\n  sinks: [kafka]\n  kafka:\n    producerGlobalConfig:\n" +
			"      metadata.broker.list: kafka.events.svc:9092\n      security.protocol: sasl_ssl\n      sasl.mechanisms: SCRAM-SHA-512\n" +
			"      sasl.username: plumbline\n      sasl.password: file:///etc/plumbline/kafka/password\n" +
			"      client.id: base64://" + base64.StdEncoding.EncodeToString([]byte("client-id-from-base64")) + "\n" +
			"      ssl.ca.location: /etc/plumbline/kafka/ca.pem\n",
		"/etc/plumbline/secrets/depot-http/admin-token": strings.Repeat("t", 40),
		"/etc/plumbline/kafka/password":                 "kafka-sasl-password-value\n",
		"/etc/plumbline/kafka/ca.pem":                   "-----BEGIN CERTIFICATE-----\n",
	}
	env := map[string]string{"PGSSLMODE": "verify-full"}
	cfg, problems := config.LoadWith("/etc/plumbline/config.yaml", config.Options{
		Role:    config.RoleAPI,
		Getenv:  func(k string) string { return env[k] },
		Environ: []string{"PGSSLMODE=verify-full"},
		ReadFile: func(p string) ([]byte, error) {
			if s, ok := files[p]; ok {
				return []byte(s), nil
			}
			return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
		},
	})
	if err := config.Err(problems); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// TestKafkaSecretRedaction is UT-09 (Spec 10.6 rule 5, Spec 7.9; M5 CFG-3):
// the resolved file:// and base64:// values of the Kafka maps are known
// secrets of the api role, and the log handler replaces them; a plain value
// such as the broker list stays readable.
func TestKafkaSecretRedaction(t *testing.T) {
	cfg := loadKafkaAPI(t)
	values := SecretValues(cfg.Secrets)
	for _, want := range []string{"kafka-sasl-password-value", "client-id-from-base64"} {
		if !slices.Contains(values, want) {
			t.Errorf("%s is not a known secret", want)
		}
	}
	if slices.Contains(values, "kafka.events.svc:9092") || slices.Contains(values, "plumbline") {
		t.Error("a plain Kafka value is in the redaction list")
	}
	var buf bytes.Buffer
	log := NewLogger(NewRedactWriter(&buf, values...), LogOptions{Role: config.RoleAPI})
	log.Error("kafka dial failed", "error", "SASL auth with kafka-sasl-password-value as client-id-from-base64 at kafka.events.svc:9092")
	out := buf.String()
	if strings.Contains(out, "kafka-sasl-password-value") || strings.Contains(out, "client-id-from-base64") {
		t.Errorf("a Kafka secret reached the log: %s", out)
	}
	if !strings.Contains(out, "kafka.events.svc:9092") {
		t.Errorf("the plain broker list was redacted: %s", out)
	}
}

// TestKafkaSecretPaths is Spec 10.6 rule 4 (Spec 9.3 "Kafka files"): the
// start line of the api role lists the Kafka files it read, never a value.
func TestKafkaSecretPaths(t *testing.T) {
	cfg := loadKafkaAPI(t)
	got := SecretPaths(cfg, config.RoleAPI)
	for _, want := range []string{"/etc/plumbline/kafka/password", "/etc/plumbline/kafka/ca.pem"} {
		if !slices.Contains(got, want) {
			t.Errorf("SecretPaths = %v, want %s", got, want)
		}
	}
	for _, p := range got {
		if strings.Contains(p, "kafka-sasl-password-value") {
			t.Errorf("SecretPaths holds a value: %v", got)
		}
	}
	if slices.Contains(SecretPaths(cfg, config.RoleController), "/etc/plumbline/kafka/password") {
		t.Error("another role lists the Kafka files")
	}
}
