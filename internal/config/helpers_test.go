package config

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io/fs"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

const configPath = "/etc/plumbline/config.yaml"

// minimalYAML is the smallest file that passes the checks of every role.
const minimalYAML = "schemaVersion: 1\ngithub:\n  appId: 12345\n"

var testKeyPEM = generateKeyPEM()

func generateKeyPEM() string {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

var (
	secret40 = strings.Repeat("s", 40)
	hexKey   = strings.Repeat("ab", 32)
)

// fixture is the input of one load: the files (the YAML file at configPath
// and the secret files) and the environment.
type fixture struct {
	files map[string]string
	env   map[string]string
	role  Role
}

// newFixture returns the inputs of a role that passes every check with the
// default values: the secret files at their default paths and PGSSLMODE.
func newFixture(role Role, yaml string) *fixture {
	f := &fixture{files: map[string]string{configPath: yaml}, env: map[string]string{}, role: role}
	if role.HasDatabase() {
		f.env["PGSSLMODE"] = "verify-full"
	}
	switch role {
	case RoleController:
		f.files["/etc/plumbline/secrets/github-app/private-key.pem"] = testKeyPEM
		f.files["/etc/plumbline/secrets/depot-kv/admin-password"] = secret40 + "\n"
	case RoleWebhook:
		f.files["/etc/plumbline/secrets/webhook/secret"] = secret40 + "\n"
	case RoleAPI:
		f.files["/etc/plumbline/secrets/depot-http/admin-token"] = secret40 + "\n"
	case RoleDepotHTTP:
		f.files["/etc/plumbline/secrets/depot-http/admin-token"] = secret40 + "\n"
	}
	return f
}

func (f *fixture) readFile(path string) ([]byte, error) {
	s, ok := f.files[path]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
	}
	return []byte(s), nil
}

func (f *fixture) options() Options {
	environ := make([]string, 0, len(f.env))
	for k, v := range f.env {
		environ = append(environ, k+"="+v)
	}
	return Options{
		Role:     f.role,
		Getenv:   func(k string) string { return f.env[k] },
		Environ:  environ,
		ReadFile: f.readFile,
	}
}

func (f *fixture) load() (*Config, []Problem) { return LoadWith(configPath, f.options()) }

// mustLoad loads and fails the test on any error.
func (f *fixture) mustLoad(t *testing.T) *Config {
	t.Helper()
	cfg, problems := f.load()
	if err := Err(problems); err != nil {
		t.Fatalf("unexpected problems: %v", err)
	}
	return cfg
}

// wantProblem loads and fails the test unless a problem (not a warning)
// has the path and contains each text.
func (f *fixture) wantProblem(t *testing.T, path string, texts ...string) {
	t.Helper()
	cfg, problems := f.load()
	for _, p := range problems {
		ok := !p.Warning && p.Path == path
		for _, text := range texts {
			ok = ok && strings.Contains(p.Message, text)
		}
		if ok {
			if cfg != nil {
				t.Errorf("Load returned a config with an error")
			}
			return
		}
	}
	t.Errorf("want a problem at %q with %q, got %v", path, texts, problems)
}

// wantOneProblem is wantProblem for the bad case of a CHK rule: UT-01
// (Spec 13.2.5) "Each rule CHK-01 to CHK-25 of Section 9.8 must refuse its
// bad case with one problem line". The load gives exactly one problem that
// is not a warning, at the path and with each text.
func (f *fixture) wantOneProblem(t *testing.T, path string, texts ...string) {
	t.Helper()
	_, problems := f.load()
	var errs []Problem
	for _, p := range problems {
		if !p.Warning {
			errs = append(errs, p)
		}
	}
	if len(errs) != 1 {
		t.Errorf("want one problem line (UT-01), got %d: %v", len(errs), errs)
	}
	f.wantProblem(t, path, texts...)
}

// valueAt returns the value of a key path such as "server.leaderLease.ttl"
// or "pools[0].class", in the fmt.Sprint form.
func valueAt(t *testing.T, cfg *Config, path string) string {
	t.Helper()
	v := reflect.ValueOf(cfg).Elem()
	for _, part := range strings.Split(path, ".") {
		name, idx, hasIdx := strings.Cut(part, "[")
		if v.Kind() == reflect.Map {
			v = v.MapIndex(reflect.ValueOf(name))
		} else {
			fields := yamlFields(v.Type())
			i, ok := fields[name]
			if !ok {
				t.Fatalf("no key %q in %s", name, path)
			}
			v = v.Field(i)
		}
		if hasIdx {
			n, _ := strconv.Atoi(strings.TrimSuffix(idx, "]"))
			v = v.Index(n)
		}
		if v.Kind() == reflect.Pointer {
			v = v.Elem()
		}
	}
	if !v.IsValid() {
		return "<invalid>"
	}
	return fmt.Sprint(v.Interface())
}
