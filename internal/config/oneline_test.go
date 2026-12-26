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
	return withValueIn(t, everyListYAML, p, x)
}

// withValueIn returns the YAML document base with the value x at the path p.
func withValueIn(t *testing.T, base string, p keyPath, x any) string {
	t.Helper()
	var doc any
	if err := yaml.Unmarshal([]byte(base), &doc); err != nil {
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

// linePaths returns the sorted paths of the problems of the load: the lines
// that are not warnings, or the warnings.
func linePaths(f *fixture, warnings bool) ([]string, []Problem) {
	_, problems := f.load()
	var paths []string
	var lines []Problem
	for _, p := range problems {
		if p.Warning == warnings {
			paths = append(paths, p.Path)
			lines = append(lines, p)
		}
	}
	sort.Strings(paths)
	return paths, lines
}

// wantLines fails the test unless the lines that are not warnings have
// exactly the paths want.
func wantLines(t *testing.T, name string, f *fixture, want ...string) {
	t.Helper()
	sort.Strings(want)
	if got, lines := linePaths(f, false); !reflect.DeepEqual(got, want) && (len(got) > 0 || len(want) > 0) {
		t.Errorf("%s: want the lines of %v, got %v", name, want, lines)
	}
}

// remediateHostsYAML is a good document with the remediate scheduler on. The
// OSV export entry (depot.http.hosts[0]) and the github.com entry
// (depot.http.hosts[1]) allow the paths that CHK-23 looks for by a rule
// (Spec 4.11.3, Spec 6.8). In remediatePassYAML, the two entries allow them
// by otherPaths: pass.
const (
	remediateHostsYAML = minimalYAML + remediateReady + `tenants: [{id: t, orgs: [Acme]}]
schedulers: {remediate: {enabled: true}}
depot:
  http:
    hosts:
      - {host: osv-vulnerabilities.storage.googleapis.com, rules: [{path: /*/all.zip, class: osv}], redirectTargets: [r.example.com], budget: {concurrency: 2}}
      - {host: github.com, rules: [{path: /renovatebot/osv-offline/releases/latest/download/osv-offline.zip, class: osv}], redirectTargets: [r.example.com], budget: {concurrency: 2}}
`
	remediatePassYAML = minimalYAML + remediateReady + `tenants: [{id: t, orgs: [Acme]}]
schedulers: {remediate: {enabled: true}}
depot:
  http:
    hosts:
      - {host: osv-vulnerabilities.storage.googleapis.com, rules: [{path: /x, class: pass}], otherPaths: pass, redirectTargets: [r.example.com], budget: {concurrency: 2}}
      - {host: github.com, rules: [{path: /x, class: pass}], otherPaths: pass, redirectTargets: [r.example.com], budget: {concurrency: 2}}
`
)

// TestOneLineForAllowlistEntry is UT-01 (Spec 13.2.5) for the CHK-23 rules
// that look up an entry of depot.http.hosts by its host and read its rules
// and otherPaths: the OSV export entry of the remediate scan (Spec 4.11.3)
// and the github.com entry of OSV_OFFLINE_DATABASE_URL (Spec 6.8). For each
// key of the two entries, a value that cannot be decoded, and a value that
// its type or CHK-23 refuses, give one line: the line of the key. Spec 9.8
// "Report": no later rule judges the default that such a key keeps, and a
// rule that looks for a name in a list with such a value gives no line for
// the name.
func TestOneLineForAllowlistEntry(t *testing.T) {
	type badKey struct {
		path  string
		value any
		doc   string
	}
	var keys []badKey
	for _, doc := range []string{remediateHostsYAML, remediatePassYAML} {
		add := func(p keyPath, x any) { keys = append(keys, badKey{p.String(), x, withValueIn(t, doc, p, x)}) }
		cfg := goodFixture(RoleCheck, doc).mustLoad(t)
		for i, e := range cfg.Depot.HTTP.Hosts {
			base := keyPath{"depot", "http", "hosts", i}
			walkKeys(t, reflect.ValueOf(e), base, func(p keyPath, typ reflect.Type) {
				add(p, nil)
				for typ.Kind() == reflect.Pointer {
					typ = typ.Elem()
				}
				if typ == reflect.TypeOf("") {
					add(p, 5)
				} else {
					add(p, "x y")
				}
			})
			at := func(parts ...any) keyPath { return append(base[:len(base):len(base)], parts...) }
			// The pattern tag of host, and the DNS name rule of CHK-23.
			for _, h := range []string{strings.ToUpper(e.Host[:1]) + e.Host[1:], "x.example.com:443", "x..example.com", "192.0.2.1"} {
				add(at("host"), h)
			}
			// The pattern tag of a rule path, and the glob of CHK-23.
			for _, path := range []string{"", "*/all.zip", "/**all.zip"} {
				add(at("rules", 0, "path"), path)
			}
			add(at("otherPaths"), "allow") // the enum
		}
	}
	if len(keys) < 100 {
		t.Errorf("the walk gives %d bad values; it does not reach each key of the two entries", len(keys))
	}
	eachRole(t, func(t *testing.T, role Role) {
		goodFixture(role, remediateHostsYAML).mustLoad(t)
		goodFixture(role, remediatePassYAML).mustLoad(t)
		for _, k := range keys {
			if errs := errorsOf(goodFixture(role, k.doc)); len(errs) != 1 || errs[0].Path != k.path {
				t.Errorf("%s: %v: want one line of the key, got %v", k.path, k.value, errs)
			}
		}
	})
}

// TestOneLineForAllowlistRules is UT-01 for the inputs of the CHK-23 rules of
// the allowlist that are not keys of the entry (Spec 9.8 "Report"). A switch
// that gates such a rule and that cannot be decoded keeps a default that
// says nothing about the value of the operator: depot.http.enabled gates the
// rules "With depot.http.enabled: true" and the OSV export rule, and the
// remediate switches gate the remediate rules. The entry of a host that is
// listed twice is not known. A fault of another key is a fault of its own,
// and the rule keeps its line.
func TestOneLineForAllowlistRules(t *testing.T) {
	const (
		osv = "{host: osv-vulnerabilities.storage.googleapis.com, rules: [{path: /*/all.zip, class: osv}]}"
		gh  = "{host: github.com, otherPaths: pass}"
		on  = minimalYAML + remediateReady + "tenants: [{id: t, orgs: [Acme]}]\nschedulers: {remediate: {enabled: true}}\n"
	)
	hosts := func(entries ...string) string {
		return "depot: {http: {hosts: [" + strings.Join(entries, ", ") + "]}}\n"
	}
	tenantOn := func(remediate string) string {
		return minimalYAML + remediateReady + "tenants: [{id: t, orgs: [Acme], remediate: " + remediate + "}]\n"
	}
	env := with(goodFixture(RoleController, minimalYAML+hosts("{host: h.example.com}")), func(f *fixture) {
		f.env["PLUMBLINE_DEPOT_HTTP_ENABLED"] = "x y"
	})
	for _, tc := range []struct {
		name string
		f    *fixture
		want []string // the paths of the lines
	}{
		// depot.http.enabled that cannot be decoded keeps the default true.
		{"enabled null", goodFixture(RoleController, minimalYAML+"depot: {http: {enabled: null, hosts: [{host: h.example.com}]}}\n"), []string{"depot.http.enabled"}},
		{"enabled yes", goodFixture(RoleController, minimalYAML+"depot: {http: {enabled: yes, hosts: [{host: h.example.com}]}}\n"), []string{"depot.http.enabled"}},
		{"enabled from the environment", env, []string{"PLUMBLINE_DEPOT_HTTP_ENABLED"}},
		{"enabled yes, remediate on", goodFixture(RoleController, on+"depot: {http: {enabled: yes, hosts: ["+gh+"]}}\n"), []string{"depot.http.enabled"}},
		// A remediate switch that cannot be decoded: the tenant inherits the
		// global switch, or the global switch keeps the default false.
		{"tenant switch null", goodFixture(RoleController, tenantOn("{enabled: null}")+"schedulers: {remediate: {enabled: true}}\ndepot: {http: {enabled: false}}\n"), []string{"tenants[0].remediate.enabled"}},
		{"tenant remediate null", goodFixture(RoleController, tenantOn("null")+"schedulers: {remediate: {enabled: true}}\ndepot: {http: {enabled: false}}\n"), []string{"tenants[0].remediate"}},
		{"tenant remediate 5", goodFixture(RoleController, tenantOn("5")+"schedulers: {remediate: {enabled: true}}\ndepot: {http: {enabled: false}}\n"), []string{"tenants[0].remediate"}},
		{"global switch yes", goodFixture(RoleController, minimalYAML+remediateReady+"tenants: [{id: t, orgs: [Acme]}]\nschedulers: {remediate: {enabled: yes}}\ndepot: {http: {enabled: false}}\n"), []string{"schedulers.remediate.enabled"}},
		// The switch of the tenant is on: the global switch does not matter.
		{"global switch yes, tenant on", goodFixture(RoleController, tenantOn("{enabled: true}")+"schedulers: {remediate: {enabled: yes}}\ndepot: {http: {enabled: false}}\n"),
			[]string{"schedulers.remediate.enabled", "depot.http.enabled"}},
		// The entry of a host that is listed twice is not known.
		{"osv entry twice", goodFixture(RoleController, on+hosts("{host: osv-vulnerabilities.storage.googleapis.com, rules: [{path: /npm/all.zip, class: osv}]}", osv, gh)), []string{"depot.http.hosts[1].host"}},
		{"github.com entry twice", goodFixture(RoleController, minimalYAML+hosts("{host: github.com}", gh)), []string{"depot.http.hosts[1].host"}},
		// Faults of their own: each keeps its line.
		{"bad budget of another host", goodFixture(RoleController, on+hosts("{host: h.example.com, budget: {concurrency: x}}", gh)), []string{"depot.http.hosts[0].budget.concurrency", "depot.http.hosts"}},
		{"bad redirect target of another host", goodFixture(RoleController, on+hosts("{host: h.example.com, redirectTargets: [5]}", gh)), []string{"depot.http.hosts[0].redirectTargets[0]", "depot.http.hosts"}},
		{"another host twice", goodFixture(RoleController, on+hosts("{host: h.example.com}", "{host: h.example.com}", gh)), []string{"depot.http.hosts[1].host", "depot.http.hosts"}},
		{"bad class in the osv entry", goodFixture(RoleController, on+hosts("{host: osv-vulnerabilities.storage.googleapis.com, rules: [{path: /npm/all.zip, class: 5}]}", gh)), []string{"depot.http.hosts[0].rules[0].class", "depot.http.hosts"}},
		{"bad budget of the osv entry", goodFixture(RoleController, on+hosts("{host: osv-vulnerabilities.storage.googleapis.com, rules: [{path: /npm/all.zip, class: osv}], budget: {concurrency: x}}", gh)), []string{"depot.http.hosts[0].budget.concurrency", "depot.http.hosts"}},
		{"bad github.com entry, osv entry missing", goodFixture(RoleController, on+hosts("{host: github.com, otherPaths: allow}")), []string{"depot.http.hosts[0].otherPaths", "depot.http.hosts"}},
	} {
		wantLines(t, tc.name, tc.f, tc.want...)
	}
}

// TestOneLineForQueueNames is UT-01 for the rules that look for a name in
// queues: CHK-10 and CHK-19 (Spec 9.8). A queues name that cannot be decoded
// or that its pattern refuses hides the name from the lookup, and the line
// of that name stands alone (Spec 9.8 "Report"). A queue that no entry can
// declare is a fault of its own, whatever the queues section holds: main,
// all and null are reserved, and a name matches the pattern of queues[].name
// (Spec 9.2; EE-052, EE-053, TM-23). A value of another key of an entry says
// nothing about the names.
func TestOneLineForQueueNames(t *testing.T) {
	const bad = "queues: [{name: q}, {name: 5}]\n"
	exec := func(q string) string {
		return poolYAML("    queues: [" + q + "]\n    depot: {kv: ro}\n    renovateConfig: {allowScripts: true}\n")
	}
	org := func(q string) string { return "assignments: {orgs: {acme: " + q + "}}\n" }
	repo := func(q string) string { return "assignments: {repos: {acme/r: " + q + "}}\n" }
	for _, tc := range []struct {
		name, yaml string
		want       []string // the paths of the lines
	}{
		// The name lookup gives no line.
		{"org, name 5", bad + org("other"), []string{"queues[1].name"}},
		{"repo, name null", "queues: [{name: q}, {name: null}]\n" + repo("other"), []string{"queues[1].name"}},
		{"org, entry 5", "queues: [{name: q}, 5]\n" + org("other"), []string{"queues[1]"}},
		{"org, name missing", "queues: [{name: q}, {description: d}]\n" + org("other"), []string{"queues[1].name"}},
		{"org, name refused", "queues: [{name: Canary}]\n" + org("canary"), []string{"queues[0].name"}},
		{"repo, name refused", "queues: [{name: Canary}]\n" + repo("canary"), []string{"queues[0].name"}},
		{"exec pool, name 5", bad + exec("other"), []string{"queues[1].name"}},
		{"exec pool, name refused", "queues: [{name: Canary}]\n" + exec("canary"), []string{"queues[0].name"}},
		// A queue that no entry of queues can declare (EE-052, EE-053, TM-23).
		{"org all", bad + org("all"), []string{"queues[1].name", "assignments.orgs.acme"}},
		{"org main", bad + org("main"), []string{"queues[1].name", "assignments.orgs.acme"}},
		{"org null", bad + org(`"null"`), []string{"queues[1].name", "assignments.orgs.acme"}},
		{"org empty", bad + org(`""`), []string{"queues[1].name", "assignments.orgs.acme"}},
		{"org upper case", bad + org("Canary"), []string{"queues[1].name", "assignments.orgs.acme"}},
		{"repo all", bad + repo("all"), []string{"queues[1].name", "assignments.repos.acme/r"}},
		{"repo null", bad + repo(`"null"`), []string{"queues[1].name", "assignments.repos.acme/r"}},
		{"repo empty", bad + repo(`""`), []string{"queues[1].name", "assignments.repos.acme/r"}},
		{"repo upper case", bad + repo("Canary"), []string{"queues[1].name", "assignments.repos.acme/r"}},
		{"repo main", bad + repo("main"), []string{"queues[1].name"}},
		{"exec pool all", bad + exec("all"), []string{"queues[1].name", "pools[0].queues[0]"}},
		{"exec pool null", bad + exec(`"null"`), []string{"queues[1].name", "pools[0].queues[0]"}},
		{"exec pool upper case", bad + exec("Canary"), []string{"queues[1].name", "pools[0].queues[0]"}},
		// A value of another key of an entry.
		{"org, description 5", "queues: [{name: q, description: 5}]\n" + org("other"), []string{"queues[0].description", "assignments.orgs.acme"}},
		{"repo, locked yes", "queues: [{name: q, locked: yes}]\n" + repo("other"), []string{"queues[0].locked", "assignments.repos.acme/r"}},
		{"exec pool, description 5", "queues: [{name: q, description: 5}]\n" + exec("other"), []string{"queues[0].description", "pools[0].queues[0]"}},
	} {
		wantLines(t, tc.name, newFixture(RoleController, minimalYAML+tc.yaml), tc.want...)
	}
}

// TestNoWarningForUndecidedValue: a warning of Spec 9.8 does not judge the
// default of a switch that cannot be decoded, and a warning that looks for a
// name in a list with such a value gives no line for the name (Spec 9.8
// "Report"; the warnings go through the same report). The warnings that the
// decoded values give stay.
func TestNoWarningForUndecidedValue(t *testing.T) {
	const (
		mcOn       = "depot: {mergeConfidence: {enabled: true}}\n"
		tenantMC   = "tenants: [{id: t, orgs: [o], mergeConfidence: true}]\n"
		remediate  = "api: {enableReporting: true, betaPackagesEnabled: true}\nschedulers: {remediate: {enabled: true}}\n"
		twoPools   = "pools:\n  - name: p\n    image: ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:" + "%[1]s\n    packageIndex: %[2]s\n  - name: q\n    image: ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:%[1]s\n    packageIndex: false\n"
		indexTrue  = "true"
		indexYes   = "yes"
		poolMC     = "    depot: {mergeConfidence: true}\n"
		poolMCYes  = "    depot: {mergeConfidence: \"yes\"}\n"
		tenantNoMC = "tenants: [{id: t, orgs: [o]}]\n"
	)
	env := with(newFixture(RoleCheck, minimalYAML+mcOn+tenantMC), func(f *fixture) {
		f.env["PLUMBLINE_DEPOT_MERGE_CONFIDENCE_ENABLED"] = "x y"
	})
	for _, tc := range []struct {
		name string
		f    *fixture
		want []string // the paths of the warnings
	}{
		// Merge Confidence (Spec 6.12, M5 Q-96).
		{"global switch quoted yes", newFixture(RoleCheck, minimalYAML+"depot: {mergeConfidence: {enabled: \"yes\"}}\n"+tenantMC), nil},
		{"global switch plain yes", newFixture(RoleCheck, minimalYAML+"depot: {mergeConfidence: {enabled: yes}}\n"+tenantMC+poolYAML(poolMC)), nil},
		{"global switch from the environment", env, nil},
		{"pool switch yes", newFixture(RoleCheck, minimalYAML+mcOn+tenantMC+poolYAML(poolMCYes)), nil},
		{"tenant switch yes", newFixture(RoleCheck, minimalYAML+mcOn+"tenants: [{id: t, orgs: [o], mergeConfidence: \"yes\"}]\n"+poolYAML(poolMC)), nil},
		{"tenants not a list", newFixture(RoleCheck, minimalYAML+mcOn+"tenants: 5\n"+poolYAML(poolMC)), nil},
		{"pools not a list", newFixture(RoleCheck, minimalYAML+mcOn+tenantMC+"pools: 5\n"), nil},
		{"tenant entry 5", newFixture(RoleCheck, minimalYAML+mcOn+"tenants: [5]\n"+poolYAML(poolMC)), nil},
		// The decoded values show that no pair has both switches on.
		{"tenant switch yes, no pool switch", newFixture(RoleCheck, minimalYAML+mcOn+"tenants: [{id: t, orgs: [o], mergeConfidence: \"yes\"}]\n"+poolYAML("")), []string{"depot.mergeConfidence.enabled"}},
		{"pool switch yes, no tenant switch", newFixture(RoleCheck, minimalYAML+mcOn+tenantNoMC+poolYAML(poolMCYes)), []string{"depot.mergeConfidence.enabled"}},
		{"tenant switch on, global off", newFixture(RoleCheck, minimalYAML+"tenants: [{id: t, orgs: [o], mergeConfidence: true}, {id: u, orgs: [p], mergeConfidence: \"yes\"}]\n"), []string{"tenants[0].mergeConfidence"}},
		// The pool queue warning looks for a name in queues.
		{"queue name null", newFixture(RoleCheck, minimalYAML+"queues: [{name: null}]\n"+poolYAML("    queues: [q]\n")), nil},
		{"queue name refused", newFixture(RoleCheck, minimalYAML+"queues: [{name: Q}]\n"+poolYAML("    queues: [q]\n")), nil},
		{"queue description 5", newFixture(RoleCheck, minimalYAML+"queues: [{name: q, description: 5}]\n"+poolYAML("    queues: [other]\n")), []string{"pools[0].queues[0]"}},
		// No name of queues can declare null or a name that its pattern
		// refuses, so the warning does not wait for the names.
		{"pool queue null, queue name null", newFixture(RoleCheck, minimalYAML+"queues: [{name: null}]\n"+poolYAML("    queues: [\"null\"]\n")), []string{"pools[0].queues[0]"}},
		{"pool queue refused, queue name null", newFixture(RoleCheck, minimalYAML+"queues: [{name: null}]\n"+poolYAML("    queues: [Q]\n")), []string{"pools[0].queues[0]"}},
		// The packageIndex warning of the remediate scheduler (Spec 4.11).
		{"packageIndex yes", newFixture(RoleCheck, minimalYAML+remediate+tenantNoMC+fmt.Sprintf(twoPools, digest, indexYes)), nil},
		{"tenant remediate switch null", newFixture(RoleCheck, minimalYAML+remediate+"tenants: [{id: t, orgs: [o], remediate: {enabled: null}}]\n"+fmt.Sprintf(twoPools, digest, indexTrue)), nil},
		{"packageIndex of the other pool", newFixture(RoleCheck, minimalYAML+remediate+tenantNoMC+fmt.Sprintf(twoPools, digest, indexTrue)), []string{"pools[1].packageIndex"}},
	} {
		got, lines := linePaths(tc.f, true)
		if !reflect.DeepEqual(got, tc.want) && (len(got) > 0 || len(tc.want) > 0) {
			t.Errorf("%s: want the warnings of %v, got %v", tc.name, tc.want, lines)
		}
		if errs := errorsOf(tc.f); len(tc.want) == 0 && len(errs) != 1 {
			t.Errorf("%s: want the one line of the value, got %v", tc.name, errs)
		}
	}
}

// TestOneLineForTenantOrgs is UT-01 for the remediate part of CHK-07, which
// looks for each key of schedulers.remediate.orgs in tenants[].orgs (Spec
// 4.11.2). An organization of tenants that cannot be decoded or that is no
// organization name hides the key from the lookup, and its line stands
// alone (Spec 9.8 "Report"). A key that is no organization name is in no
// tenant whatever such a value is. A value of another key of a tenant says
// nothing about the organizations.
func TestOneLineForTenantOrgs(t *testing.T) {
	key := func(org string) string { return "schedulers: {remediate: {orgs: {" + org + ": {minSeverity: LOW}}}}\n" }
	for _, tc := range []struct {
		name, yaml string
		want       []string // the paths of the lines
	}{
		{"org 5", "tenants: [{id: t, orgs: [acme, 5]}]\n" + key("acne"), []string{"tenants[0].orgs[1]"}},
		{"orgs null", "tenants: [{id: t, orgs: null}, {id: u, orgs: [acme]}]\n" + key("acne"), []string{"tenants[0].orgs"}},
		{"tenant 5", "tenants: [5, {id: u, orgs: [acme]}]\n" + key("acne"), []string{"tenants[0]"}},
		{"org refused", "tenants: [{id: t, orgs: [\"ac me\"]}]\n" + key("acme"), []string{"tenants[0].orgs[0]"}},
		{"key no org name", "tenants: [{id: t, orgs: [acme, 5]}]\n" + key(`"ac me"`), []string{"tenants[0].orgs[1]", "schedulers.remediate.orgs.ac me"}},
		{"another key of a tenant", "tenants: [{id: t, orgs: [acme], maxConcurrentJobs: x}]\n" + key("acne"), []string{"tenants[0].maxConcurrentJobs", "schedulers.remediate.orgs.acne"}},
		// CHK-07 presetRepositories looks for the owner in orgs of the same
		// tenant (Spec 5.5.8).
		{"preset, org 5", "tenants: [{id: t, orgs: [5], presetRepositories: [acme/r]}]\n", []string{"tenants[0].orgs[0]"}},
		{"preset, org refused", "tenants: [{id: t, orgs: [\"ac me\"], presetRepositories: [acme/r]}]\n", []string{"tenants[0].orgs[0]"}},
		{"preset, org of another tenant refused", "tenants: [{id: t, orgs: [acme], presetRepositories: [acne/r]}, {id: u, orgs: [\"b c\"]}]\n", []string{"tenants[0].presetRepositories[0]", "tenants[1].orgs[0]"}},
	} {
		wantLines(t, tc.name, newFixture(RoleController, minimalYAML+tc.yaml), tc.want...)
	}
}

// TestNamePatternsMatchTags: the patterns that the name lookups of the
// checks use are the pattern tags of the schema (Spec 9.2), so a lookup
// treats a name as refused exactly when the type refuses it.
func TestNamePatternsMatchTags(t *testing.T) {
	for _, tc := range []struct {
		typ   reflect.Type
		field string
		re    string
	}{
		{reflect.TypeOf(Queue{}), "Name", queueNameRe.String()},
		{reflect.TypeOf(DepotHost{}), "Host", hostPatternRe.String()},
	} {
		f, _ := tc.typ.FieldByName(tc.field)
		if got := f.Tag.Get("pattern"); got != tc.re {
			t.Errorf("%s.%s: the pattern tag is %q, the check uses %q", tc.typ.Name(), tc.field, got, tc.re)
		}
	}
}

// TestRemediateOnMatchesConfig: with every value decoded, the gate of the
// remediate rules of CHK-23 and of the packageIndex warning is
// Config.RemediateOn, the gate of the scheduler entry (Spec 4.11.2, M5 Q-66).
func TestRemediateOnMatchesConfig(t *testing.T) {
	on, off := true, false
	decided := func(string) bool { return false }
	for _, global := range []bool{false, true} {
		for _, tenants := range [][]Tenant{
			nil,
			{{ID: "t"}},
			{{ID: "t", Remediate: &TenantRemediate{}}},
			{{ID: "t", Remediate: &TenantRemediate{Enabled: &on}}},
			{{ID: "t", Remediate: &TenantRemediate{Enabled: &off}}},
			{{ID: "t", Remediate: &TenantRemediate{Enabled: &off}}, {ID: "u"}},
		} {
			c := &Config{Tenants: tenants}
			c.Schedulers.Remediate.Enabled = global
			if got, want := remediateOn(c, decided), c.RemediateOn(); got != want {
				t.Errorf("global %v, tenants %+v: remediateOn %v, RemediateOn %v", global, tenants, got, want)
			}
		}
	}
}

// TestOneLineForSecretFileGate is UT-01 for CHK-03 (Spec 9.3) and the key
// file of CHK-16 (Spec 6.12): a switch that decides whether the role needs
// a secret file and that cannot be decoded keeps its default, or the value
// of the file that its environment variable overrides, and no rule judges
// that value (Spec 9.8 "Report"). The file is missing in each case, so a
// judged value gives a second line.
func TestOneLineForSecretFileGate(t *testing.T) {
	const (
		appKey   = "/etc/plumbline/secrets/github-app/private-key.pem"
		password = "/etc/plumbline/secrets/depot-kv/admin-password"
		token    = "/etc/plumbline/secrets/depot-http/admin-token"
		mcKey    = "/etc/plumbline/mc/key"
		mcOn     = "depot: {mergeConfidence: {enabled: true}}\n"
	)
	for _, tc := range []struct {
		name, yaml, file string
		role             Role
		env              map[string]string
		want             []string // the paths of the lines
	}{
		{"platform.type 5", "platform: {type: 5}\n", appKey, RoleController, nil, []string{"platform.type"}},
		{"platform.type null", "platform: {type: null}\n", appKey, RoleController, nil, []string{"platform.type"}},
		{"depot.kv.enabled yes", "depot: {kv: {enabled: yes}}\n", password, RoleController, nil, []string{"depot.kv.enabled"}},
		{"depot.http.enabled yes", "depot: {http: {enabled: yes}}\n", token, RoleAPI, nil, []string{"depot.http.enabled"}},
		{"depot.http.enabled from the environment", "", token, RoleAPI, map[string]string{"PLUMBLINE_DEPOT_HTTP_ENABLED": "x y"}, []string{"PLUMBLINE_DEPOT_HTTP_ENABLED"}},
		// A decoded switch still asks for its file.
		{"platform.type github", "platform: {type: github}\n", appKey, RoleController, nil, []string{"github.appKeyFile"}},
		{"depot.kv.enabled true", "depot: {kv: {enabled: true}}\n", password, RoleController, nil, []string{"depot.kv.adminPasswordFile"}},
		{"depot.http.enabled true", "depot: {http: {enabled: true}}\n", token, RoleAPI, nil, []string{"depot.http.adminTokenFile"}},
		// depot-http needs its token whatever the switch holds.
		{"depot-http role", "depot: {http: {enabled: yes}}\n", token, RoleDepotHTTP, nil, []string{"depot.http.adminTokenFile", "depot.http.enabled"}},
		// CHK-16: the environment overrides the switch of the file.
		{"mergeConfidence.enabled from the environment", mcOn, mcKey, RoleDepotHTTP, map[string]string{"PLUMBLINE_DEPOT_MERGE_CONFIDENCE_ENABLED": "x y"}, []string{"PLUMBLINE_DEPOT_MERGE_CONFIDENCE_ENABLED"}},
		{"mergeConfidence.enabled true", mcOn, mcKey, RoleDepotHTTP, nil, []string{"depot.mergeConfidence.keyFile"}},
	} {
		f := newFixture(tc.role, minimalYAML+tc.yaml)
		delete(f.files, tc.file)
		for k, v := range tc.env {
			f.env[k] = v
		}
		wantLines(t, tc.name, f, tc.want...)
	}
}

// TestOneLineForMergeConfidenceNeedsHTTP is UT-01 for the CHK-16 rule that
// depot.mergeConfidence.enabled: true needs depot.http.enabled: true (Spec
// 6.12): a depot.http.enabled that cannot be decoded keeps its default or
// the value of the file that its environment variable overrides, and the
// rule does not judge that value (Spec 9.8 "Report").
func TestOneLineForMergeConfidenceNeedsHTTP(t *testing.T) {
	const on = "depot: {http: {enabled: false}, mergeConfidence: {enabled: true}}\n"
	for _, tc := range []struct {
		name, yaml string
		env        map[string]string
		want       []string // the paths of the lines
	}{
		{"depot.http.enabled from the environment", on, map[string]string{"PLUMBLINE_DEPOT_HTTP_ENABLED": "x y"}, []string{"PLUMBLINE_DEPOT_HTTP_ENABLED"}},
		{"depot.http.enabled yes", "depot: {http: {enabled: yes}, mergeConfidence: {enabled: true}}\n", nil, []string{"depot.http.enabled"}},
		{"depot.http.enabled false", on, nil, []string{"depot.mergeConfidence.enabled"}},
	} {
		f := newFixture(RoleController, minimalYAML+tc.yaml)
		for k, v := range tc.env {
			f.env[k] = v
		}
		wantLines(t, tc.name, f, tc.want...)
	}
}
