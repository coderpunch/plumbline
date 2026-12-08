package cluster

// The parsers of ET-10 (et10_test.go) and their tests on fixed data. This
// file has no build tag, so the parsers are tested in each `go test ./...`
// without h3xinfra (M4 Q-96).

import (
	"bufio"
	"encoding/json"
	"errors"
	"html"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

var (
	formRE  = regexp.MustCompile(`(?is)<form\b[^>]*>.*?</form>`)
	inputRE = regexp.MustCompile(`(?is)<input\b[^>]*>`)
	attrRE  = regexp.MustCompile(`(?is)\b([a-z_:-]+)\s*=\s*("([^"]*)"|'([^']*)')`)
)

// attrs returns the attributes of one tag, HTML-unescaped.
func attrs(tag string) map[string]string {
	out := map[string]string{}
	open := tag
	if i := strings.Index(tag, ">"); i >= 0 {
		open = tag[:i]
	}
	for _, m := range attrRE.FindAllStringSubmatch(open, -1) {
		v := m[3]
		if m[4] != "" {
			v = m[4]
		}
		out[strings.ToLower(m[1])] = html.UnescapeString(v)
	}
	return out
}

// parseLoginForm returns the action and the hidden fields of the Keycloak
// login form (the form with the id kc-form-login, else the only form with
// a password input). The caller adds username and password; it never logs
// them.
func parseLoginForm(body []byte) (action string, fields url.Values, err error) {
	var chosen string
	var withPassword []string
	for _, f := range formRE.FindAllString(string(body), -1) {
		if attrs(f)["id"] == "kc-form-login" {
			chosen = f
			break
		}
		if strings.Contains(strings.ToLower(f), `type="password"`) {
			withPassword = append(withPassword, f)
		}
	}
	if chosen == "" && len(withPassword) == 1 {
		chosen = withPassword[0]
	}
	if chosen == "" {
		return "", nil, errors.New("no Keycloak login form (kc-form-login) in the page")
	}
	action = attrs(chosen)["action"]
	if action == "" {
		return "", nil, errors.New("the login form has no action")
	}
	fields = url.Values{}
	for _, in := range inputRE.FindAllString(chosen, -1) {
		a := attrs(in)
		if strings.EqualFold(a["type"], "hidden") && a["name"] != "" {
			fields.Set(a["name"], a["value"])
		}
	}
	return action, fields, nil
}

// algRecord is one log line "a gateway session was created" of the api
// role (Spec 8.5; M4 Q-89): the alg and the kid of the ID token, never the
// token.
type algRecord struct {
	Alg, Kid, Time string
}

const gatewaySessionMsg = "a gateway session was created"

var textAttrRE = regexp.MustCompile(`(\w+)=("(?:[^"\\]|\\.)*"|\S+)`)

// parseGatewaySessionLogs returns the records of the log lines of the api
// role in logs, in the JSON format and in the text format of slog (Spec
// 10.1 rule 2).
func parseGatewaySessionLogs(logs string) []algRecord {
	var out []algRecord
	sc := bufio.NewScanner(strings.NewReader(logs))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.Contains(line, gatewaySessionMsg) {
			continue
		}
		if strings.HasPrefix(line, "{") {
			var m map[string]any
			if json.Unmarshal([]byte(line), &m) != nil || m["msg"] != gatewaySessionMsg {
				continue
			}
			alg, _ := m["alg"].(string)
			kid, _ := m["kid"].(string)
			ts, _ := m["time"].(string)
			out = append(out, algRecord{alg, kid, ts})
			continue
		}
		kv := map[string]string{}
		for _, m := range textAttrRE.FindAllStringSubmatch(line, -1) {
			v := m[2]
			if strings.HasPrefix(v, `"`) {
				if u, err := unquote(v); err == nil {
					v = u
				}
			}
			kv[m[1]] = v
		}
		if kv["msg"] == gatewaySessionMsg {
			out = append(out, algRecord{kv["alg"], kv["kid"], kv["time"]})
		}
	}
	return out
}

func unquote(s string) (string, error) {
	var v string
	err := json.Unmarshal([]byte(s), &v)
	return v, err
}

func TestET10ParseLoginForm(t *testing.T) {
	page := `<!DOCTYPE html><html><body>
<form id="kc-locale" action="/x"><input type="hidden" name="loc" value="en"></form>
<form id="kc-form-login" onsubmit="login.disabled = true; return true;"
      action="https://auth.example/realms/h3x/login-actions/authenticate?session_code=abc&amp;execution=e1&amp;client_id=plumbline&amp;tab_id=T1" method="post">
  <input tabindex="1" id="username" name="username" value="" type="text" autofocus autocomplete="off">
  <input tabindex="2" id="password" name="password" type="password" autocomplete="off">
  <input type="hidden" id="id-hidden-input" name="credentialId" value=''>
  <input type='hidden' name='extra' value='a&amp;b'>
  <input tabindex="4" name="login" id="kc-login" type="submit" value="Sign In">
</form></body></html>`
	action, fields, err := parseLoginForm([]byte(page))
	if err != nil {
		t.Fatal(err)
	}
	want := "https://auth.example/realms/h3x/login-actions/authenticate?session_code=abc&execution=e1&client_id=plumbline&tab_id=T1"
	if action != want {
		t.Errorf("action %q, want %q", action, want)
	}
	if !reflect.DeepEqual(fields, url.Values{"credentialId": {""}, "extra": {"a&b"}}) {
		t.Errorf("hidden fields %v", fields)
	}
	if _, _, err := parseLoginForm([]byte(`<html><form id="other" action="/y"></form></html>`)); err == nil {
		t.Error("a page without a login form gave no error")
	}
	// Another theme: no id, but the only form with a password field.
	action, _, err = parseLoginForm([]byte(`<form method="post" action="/login?x=1&amp;y=2"><input type="password" name="password"></form>`))
	if err != nil || action != "/login?x=1&y=2" {
		t.Errorf("form without id: %q, %v", action, err)
	}
}

func TestET10ParseGatewaySessionLogs(t *testing.T) {
	logs := `{"time":"2026-12-01T10:00:00Z","level":"INFO","msg":"listening","role":"api"}
{"time":"2026-12-01T10:00:01Z","level":"INFO","msg":"a gateway session was created","role":"api","version":"0.4.0","replica":"plumbline-api-0","alg":"RS256","kid":"k-1"}
time=2026-12-01T10:00:02Z level=INFO msg="a gateway session was created" role=api alg=ES256 kid="key two"
{"time":"2026-12-01T10:00:03Z","level":"INFO","msg":"something else mentions a gateway session was created","alg":"none"}
not a log line
`
	got := parseGatewaySessionLogs(logs)
	want := []algRecord{{"RS256", "k-1", "2026-12-01T10:00:01Z"}, {"ES256", "key two", "2026-12-01T10:00:02Z"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("records %+v, want %+v", got, want)
	}
}
