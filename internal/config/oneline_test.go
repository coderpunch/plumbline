package config

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// everyListYAML is a good document in which each list of mappings has an
// entry, so that walkKeys reaches the keys of the entries, and in which each
// rule that looks for a name in tenants or queues finds it (CHK-07, CHK-10,
// CHK-19). The entry of github.com is the one that CHK-23 needs.
var everyListYAML = minimalYAML + poolYAML("    queues: [q]\n    depot: {kv: ro}\n    renovateConfig: {allowScripts: true}\n") + `
tenants: [{id: a, orgs: [o], presetRepositories: [o/r]}]
queues: [{name: q}]
assignments: {orgs: {o: q}, repos: {o/r: q}}
repositoryRules: [{name: r, match: [o/r]}]
depot:
  http:
    hosts:
      - {host: h.example.com, rules: [{path: /x, class: index}], budget: {concurrency: 1}}
      - {host: github.com, rules: [{path: /renovatebot/osv-offline/releases/latest/download/osv-offline.zip, class: osv}]}
rateLimits: {hostBudgets: [{matchHost: h.example.com, option: concurrentRequestLimit, budget: 1, scope: installation}]}
schedulers: {remediate: {orgs: {o: {}}}}
ui: {publicUrl: "https://p.example.com"}
`

// keyPath is the path of a key or an entry in the YAML document: the keys
// (string) and the list indexes (int).
type keyPath []any

func (p keyPath) String() string {
	s := ""
	for _, part := range p {
		if i, ok := part.(int); ok {
			s += fmt.Sprintf("[%d]", i)
		} else {
			s = joinPath(s, part.(string))
		}
	}
	return s
}

// walkKeys calls visit for each key of the schema below v, for the first
// entry of each list and of each map, and for the keys of these entries.
func walkKeys(t *testing.T, v reflect.Value, path keyPath, visit func(keyPath, reflect.Type)) {
	t.Helper()
	sub := func(part any, v reflect.Value) {
		p := append(path[:len(path):len(path)], part)
		visit(p, v.Type())
		walkKeys(t, v, p, visit)
	}
	switch {
	case v.Type() == renovateConfigType: // a free-form object
	case v.Kind() == reflect.Pointer:
		if v.IsNil() {
			v = reflect.New(v.Type().Elem())
		}
		walkKeys(t, v.Elem(), path, visit)
	case v.Kind() == reflect.Struct:
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() && yamlKey(f) != "" && yamlKey(f) != "-" {
				sub(yamlKey(f), v.Field(i))
			}
		}
	case v.Kind() == reflect.Slice && v.Len() > 0:
		sub(0, v.Index(0))
	case v.Kind() == reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Struct {
			t.Fatalf("add an entry of %s to everyListYAML", path)
		}
		sub(0, reflect.New(v.Type().Elem()).Elem())
	case v.Kind() == reflect.Map && v.Len() > 0:
		keys := v.MapKeys()
		sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
		sub(keys[0].String(), v.MapIndex(keys[0]))
	case v.Kind() == reflect.Map:
		sub("x", reflect.New(v.Type().Elem()).Elem())
	}
}

// withValue returns everyListYAML with the value x at the path p.
func withValue(t *testing.T, p keyPath, x any) string {
	t.Helper()
	var doc any
	if err := yaml.Unmarshal([]byte(everyListYAML), &doc); err != nil {
		t.Fatal(err)
	}
	var set func(node any, p keyPath) any
	set = func(node any, p keyPath) any {
		if len(p) == 0 {
			return x
		}
		if i, ok := p[0].(int); ok {
			list, _ := node.([]any)
			if len(list) <= i {
				list = append(list, nil)
			}
			list[i] = set(list[i], p[1:])
			return list
		}
		m, _ := node.(map[string]any)
		if m == nil {
			m = map[string]any{}
		}
		m[p[0].(string)] = set(m[p[0].(string)], p[1:])
		return m
	}
	b, err := json.Marshal(set(doc, p)) // JSON is YAML
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// goodFixture is newFixture with the secret files of the web UI.
func goodFixture(role Role, yaml string) *fixture {
	return with(newFixture(role, yaml), func(f *fixture) {
		f.files["/etc/plumbline/secrets/ui/session-key"] = hexKey
		f.files["/etc/plumbline/secrets/ui/encryption-key"] = hexKey
	})
}

// eachRole runs test for each role, and for the check of `plumbline config
// check` (RoleCheck), in parallel.
func eachRole(t *testing.T, test func(*testing.T, Role)) {
	for _, role := range []Role{RoleController, RoleWebhook, RoleAPI, RoleDepotHTTP, RoleCheck} {
		t.Run("role "+string(role), func(t *testing.T) {
			t.Parallel()
			test(t, role)
		})
	}
}

func errorsOf(f *fixture) []Problem {
	_, problems := f.load()
	var out []Problem
	for _, p := range problems {
		if !p.Warning {
			out = append(out, p)
		}
	}
	return out
}

// TestOneLineForEachKey is UT-01 for each key of the schema, in each role: a
// value that cannot be decoded (null, a wrong type) and a text that the type
// of the key refuses give one problem line, the line of the key. No other
// rule judges the default that the key keeps (Spec 9.8 "Report").
func TestOneLineForEachKey(t *testing.T) {
	type badKey struct {
		path  string
		value any
		doc   string
		once  bool // for the rules, a wrong type is the same as null: one role is enough
	}
	var keys []badKey
	walkKeys(t, reflect.ValueOf(goodFixture(RoleCheck, everyListYAML).mustLoad(t)).Elem(), nil, func(p keyPath, typ reflect.Type) {
		add := func(x any, once bool) { keys = append(keys, badKey{p.String(), x, withValue(t, p, x), once}) }
		add(nil, false)
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		switch typ {
		case reflect.TypeOf(""):
			add(5, true)
		case reflect.TypeOf(URL("")), reflect.TypeOf(Path("")), reflect.TypeOf(Cron("")), reflect.TypeOf(Scheduler("")), reflect.TypeOf(OffOrCron("")):
			add(5, true)
			add("x y", false)
		default:
			add("x y", true)
		}
	})
	if len(keys) < 600 {
		t.Errorf("the walk gives %d bad values; it does not reach each key", len(keys))
	}
	eachRole(t, func(t *testing.T, role Role) {
		goodFixture(role, everyListYAML).mustLoad(t)
		for _, k := range keys {
			if k.once && role != RoleCheck {
				continue
			}
			if errs := errorsOf(goodFixture(role, k.doc)); len(errs) != 1 || errs[0].Path != k.path {
				t.Errorf("%s: %v: want one line of the key, got %v", k.path, k.value, errs)
			}
		}
		// The same for a value of the environment; its line names the
		// variable or the key.
		for _, f := range envFields(Defaults()) {
			if f.value.Type() == reflect.TypeOf("") || f.value.Kind() == reflect.Slice {
				continue // each text is a value
			}
			fx := goodFixture(role, everyListYAML)
			fx.env[f.name] = "x y"
			if errs := errorsOf(fx); len(errs) != 1 || (errs[0].Path != f.name && errs[0].Path != f.path) {
				t.Errorf("%s=x y: want one line, got %v", f.name, errs)
			}
		}
		// CHK-02 does not call the key missing.
		fx := newFixture(role, "schemaVersion: 1\n")
		fx.env["PLUMBLINE_GITHUB_APP_ID"] = "x1"
		fx.wantOneProblem(t, "PLUMBLINE_GITHUB_APP_ID", "github.appId")
		// The enum of platform.type is a rule of CHK-02 alone.
		fx = newFixture(role, minimalYAML)
		fx.env["PLUMBLINE_PLATFORM"] = "foo"
		fx.wantOneProblem(t, "platform.type", "CHK-02: ", "foo")
	})
}

// TestOneLineForTheDocument: a file that is no YAML mapping has one line; no
// rule then reports a missing key. The faults of the environment have their
// own lines.
func TestOneLineForTheDocument(t *testing.T) {
	eachRole(t, func(t *testing.T, role Role) {
		for doc, text := range map[string]string{
			"": "is empty", "a: [": "not valid YAML", "- x\n": "must be a mapping", "null\n": "no value", "5\n": "must be a mapping",
			"&a {schemaVersion: 1}\n": "anchors are not allowed", minimalYAML + "---\nx: 1\n": "a second document",
		} {
			newFixture(role, doc).wantOneProblem(t, "", text)
		}
	})
	f := newFixture(RoleController, "- x\n")
	f.env["PLUMBLINE_NO_SUCH_NAME"] = "x"
	if errs := errorsOf(f); len(errs) != 2 || errs[1].Path != "PLUMBLINE_NO_SUCH_NAME" {
		t.Errorf("want the line of the file and the line of the variable, got %v", errs)
	}
	// A file without a key is a mapping: each required key has its line.
	if errs := errorsOf(newFixture(RoleController, "{}\n")); len(errs) != 2 {
		t.Errorf("want the lines of schemaVersion and github.appId, got %v", errs)
	}
}

// TestNoPasswordInProblemLine: no line shows the password of a URL, a host
// or an address (Spec 9.8 "Report"), whatever rule refuses the value.
func TestNoPasswordInProblemLine(t *testing.T) {
	texts := map[string]bool{ // the keys of the type string that can hold one
		"depot.kv.address": true, "depot.http.hosts[0].host": true, "depot.http.hosts[0].redirectTargets[0]": true,
		"rateLimits.hostBudgets[0].matchHost": true, "logStore.s3.url": true, "ui.cliDocsUrlTemplate": true,
		"ui.gateway.signOutPath": true, "ui.csp.formAction": true, "ui.csp.connectSrc": true, "ui.csp.imgSrc": true,
	}
	docs, keys := map[string][]string{}, 0
	walkKeys(t, reflect.ValueOf(goodFixture(RoleCheck, everyListYAML).mustLoad(t)).Elem(), nil, func(p keyPath, typ reflect.Type) {
		if typ != reflect.TypeOf(URL("")) && !texts[p.String()] {
			return
		}
		delete(texts, p.String())
		keys++
		for _, v := range []string{
			"https://bot:hunter2@h.example.com/x?y=1#z", "http://bot:hunter2@h.example.com", "rediss://:hunter2@h.example.com:6379",
			"bot:hunter2@h.example.com:6379", "s3://bot:hunter2@bucket/x", "https://bot:hunter2;%zz@h.example.com/ x",
		} {
			docs[p.String()] = append(docs[p.String()], withValue(t, p, v))
		}
	})
	if keys < 20 || len(texts) > 0 {
		t.Errorf("the walk finds %d keys and not %v", keys, texts)
	}
	eachRole(t, func(t *testing.T, role Role) {
		for key, values := range docs {
			for _, doc := range values {
				if _, problems := goodFixture(role, doc).load(); strings.Contains(fmt.Sprint(problems), "hunter2") {
					t.Errorf("%s: a line shows the password: %v", key, problems)
				}
			}
		}
	})
}

// TestSecretFileKeyOneLine is UT-01 ("one problem line") for the secret file
// keys of each role (Spec 9.3). A value that the decoder refuses (null, or a
// number without quotes) keeps the default path, whose file is not the file
// of the operator: the line of the decoder stands alone, also when the
// default file is absent or bad. A path that is not absolute, and an empty
// path of a file that the role needs, have one line too.
func TestSecretFileKeyOneLine(t *testing.T) {
	const (
		ui = "ui: {publicUrl: \"https://p.example.com\", signInModes: [oidc, github], " +
			"oidc: {issuerUrl: \"https://auth.example.com/realms/x\", clientId: p%s}, github: {clientId: g%s}%s}\n"
		s3 = "logStore: {type: s3, s3: {url: \"s3://bucket\", region: eu-central-1, %s}}\n"
	)
	for _, tc := range []struct {
		key      string
		role     Role
		yaml     string // %s is the key with its value
		optional bool   // an empty path is no problem
	}{
		{"depot.kv.adminPasswordFile", RoleController, "depot: {kv: {%s}}\n", false},
		{"webhook.adminTokenFile", RoleController, "webhook: {%s}\n", true},
		{"webhook.secretFile", RoleWebhook, "webhook: {%s}\n", false},
		{"api.serverSecretFile", RoleAPI, "api: {%s}\n", true},
		{"depot.http.adminTokenFile", RoleAPI, "depot: {http: {%s}}\n", false},
		{"depot.http.adminTokenFile", RoleDepotHTTP, "depot: {http: {%s}}\n", false},
		{"events.http.hmacSecretFile", RoleAPI, "events: {sinks: [http], http: {url: \"https://hooks.example.com/\", %s}}\n", false},
		{"events.http.hmacSecretFile", RoleCheck, "events: {sinks: [http], http: {url: \"https://hooks.example.com/\", %s}}\n", false},
		{"ui.sessionKeyFile", RoleAPI, fmt.Sprintf(ui, "", "", ", %s"), false},
		{"ui.encryptionKeyFile", RoleAPI, fmt.Sprintf(ui, "", "", ", %s"), false},
		{"ui.oidc.clientSecretFile", RoleAPI, fmt.Sprintf(ui, ", %s", "", ""), false},
		{"ui.oidc.clientSecretFile", RoleCheck, fmt.Sprintf(ui, ", %s", "", ""), false},
		{"ui.github.clientSecretFile", RoleAPI, fmt.Sprintf(ui, "", ", %s", ""), false},
		{"ui.github.clientSecretFile", RoleAPI, "ui: {publicUrl: \"https://p.example.com\", signInModes: [gateway], gateway: {issuerUrl: \"https://auth.example.com/realms/x\", audience: p}, github: {clientId: g, %s}}\n", false},
		{"logStore.s3.accessKeyIdFile", RoleAPI, s3, false},
		{"logStore.s3.secretAccessKeyFile", RoleAPI, s3, false},
		{"depot.mergeConfidence.keyFile", RoleDepotHTTP, "depot: {mergeConfidence: {enabled: true, %s}}\n", false},
	} {
		def := valueAt(t, newFixture(tc.role, minimalYAML).mustLoad(t), tc.key)
		name := tc.key[strings.LastIndexByte(tc.key, '.')+1:]
		load := func(value, defaultFile string) *fixture {
			f := newFixture(tc.role, minimalYAML+fmt.Sprintf(tc.yaml, name+": "+value))
			for _, file := range []string{"oidc/client-secret", "github-oauth/client-secret", "s3/access-key-id", "s3/secret-access-key"} {
				f.files["/etc/plumbline/secrets/"+file] = secret40
			}
			for _, file := range []string{"session-key", "encryption-key"} {
				f.files["/etc/plumbline/secrets/ui/"+file] = hexKey
			}
			switch {
			case def == "":
			case defaultFile == "absent":
				delete(f.files, def)
			case defaultFile == "bad":
				f.files[def] = "x\ny\nz"
			case f.files[def] == "":
				f.files[def] = secret40
			}
			return f
		}
		for _, v := range []struct{ value, text string }{{"null", "no value"}, {"5", "quote the value"}, {"secret/key", "absolute path"}, {`""`, ""}} {
			for _, defaultFile := range []string{"good", "absent", "bad"} {
				t.Run(strings.Join([]string{string(tc.role), tc.key, v.value, defaultFile}, " "), func(t *testing.T) {
					f := load(v.value, defaultFile)
					if v.text == "" && tc.optional {
						f.mustLoad(t)
						return
					}
					f.wantOneProblem(t, tc.key, v.text)
				})
			}
		}
	}
	for key, yaml := range map[string]string{
		"server.clientHttpsConfigFile":         "server: {clientHttpsConfigFile: %s}\n",
		"tenants[0].hostRulesFile":             "tenants: [{id: a, orgs: [o], hostRulesFile: %s}]\n",
		"tenants[0].renovateSecretsFile":       "tenants: [{id: a, orgs: [o], renovateSecretsFile: %s}]\n",
		"tenants[0].privateKeyFile":            "tenants: [{id: a, orgs: [o], privateKeyFile: %s}]\n",
		"tenants[0].npmrcFile":                 "tenants: [{id: a, orgs: [o], npmrcFile: %s}]\n",
		"tenants[0].jobEnvFile":                "tenants: [{id: a, orgs: [o], jobEnvFile: %s}]\n",
		"repositoryRules[0].hostRulesFiles[0]": "repositoryRules: [{match: [\"o/r\"], hostRulesFiles: [%s]}]\n",
	} {
		newFixture(RoleController, minimalYAML+fmt.Sprintf(yaml, "null")).wantOneProblem(t, key, "no value")
		newFixture(RoleController, minimalYAML+fmt.Sprintf(yaml, "secret/key")).wantOneProblem(t, key, "absolute path")
	}
	f := newFixture(RoleWebhook, minimalYAML)
	f.env["PLUMBLINE_WEBHOOK_SECRET_FILE"] = "secret/key"
	f.wantOneProblem(t, "webhook.secretFile", "absolute path")
	// The environment wins over the file (Spec 9.1), so the path of the
	// environment is known, and its fault has its own line.
	f = newFixture(RoleWebhook, minimalYAML+"webhook: {secretFile: null}\n")
	f.env["PLUMBLINE_WEBHOOK_SECRET_FILE"] = "/run/absent"
	_, problems := f.load()
	if len(problems) != 2 || !strings.Contains(problems[0].Message, "no value") || !strings.Contains(problems[1].Message, "cannot read /run/absent") {
		t.Errorf("want the line of the file and the line of the environment, got %v", problems)
	}
}
