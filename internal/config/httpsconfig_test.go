package config

import (
	"slices"
	"strings"
	"testing"
)

// nodeTLSKeys are the options of Node.js tls.createServer(),
// tls.createSecureContext() and http.createServer() that a
// ServerHttpsConfig of EE can hold (Renovate spec Section 6.12). Spec
// 11.8.2 accepts none of them: "passphrase, pfx, ciphers and all other
// Node.js keys: the role does not start. The error names the key."
var nodeTLSKeys = []string{
	"passphrase", "pfx", "ciphers", "ecdhCurve", "honorCipherOrder", "secureOptions", "secureProtocol",
	"sessionIdContext", "sigalgs", "dhparam", "crl", "privateKeyEngine", "privateKeyIdentifier",
	"clientCertEngine", "ALPNProtocols", "SNICallback", "sessionTimeout", "ticketKeys", "pskCallback",
	"pskIdentityHint", "enableTrace", "handshakeTimeout", "allowPartialTrustChain", "maxHeaderSize",
	"insecureHTTPParser", "keepAliveTimeout", "requestTimeout", "headersTimeout", "noDelay",
	"keepAlive", "allowHalfOpen", "pauseOnConnect", "IncomingMessage", "ServerResponse",
}

const (
	okCert = `"cert": "file:///tls/tls.crt", "key": "file:///tls/tls.key"`
	okBase = `{"baseConfig": {` + okCert + `}}`
)

// TestUT22ServerParse is UT-22 (Spec 13.2, Spec 11.8.2): the Go subset of
// ServerHttpsConfig. Each Node.js key is refused by name, at the top, in
// baseConfig and inside an SNIConfig entry; a key with another case, an
// array for cert or key, a bad SNIConfig name and minVersion above
// maxVersion stop the start, and the error names the full path of the key.
func TestUT22ServerParse(t *testing.T) {
	type tc struct {
		name, json string
		want       []string // parts of the error; nil: no error
	}
	cases := []tc{
		{"base only", okBase, nil},
		{"sni only", `{"SNIConfig": {"a.example": {` + okCert + `}}}`, nil},
		{"both", `{"baseConfig": {` + okCert + `}, "SNIConfig": {"A.Example": {` + okCert + `}, "b.example": {` + okCert + `}}}`, nil},
		{"versions", `{"baseConfig": {` + okCert + `, "minVersion": "TLSv1.2", "maxVersion": "TLSv1.3"}}`, nil},
		{"equal versions", `{"baseConfig": {` + okCert + `, "minVersion": "TLSv1.3", "maxVersion": "TLSv1.3"}}`, nil},
		{"ca string", `{"baseConfig": {` + okCert + `, "ca": "file:///tls/ca.crt", "requestCert": true, "rejectUnauthorized": true}}`, nil},
		{"ca array", `{"baseConfig": {` + okCert + `, "ca": ["file:///tls/ca1.crt", "base64://AAAA"], "requestCert": true}}`, nil},
		{"base64 and pem", `{"baseConfig": {"cert": "-----BEGIN CERTIFICATE-----\nAA\n-----END CERTIFICATE-----\n", "key": "base64://AAAA"}}`, nil},

		{"empty", `{}`, []string{"needs baseConfig or SNIConfig"}},
		{"empty sni", `{"SNIConfig": {}}`, []string{"needs baseConfig or SNIConfig"}},
		{"not an object", `[]`, []string{"must be a JSON object"}},
		{"base null", `{"baseConfig": null}`, []string{"baseConfig: must be a JSON object"}},
		{"trailing", okBase + `{}`, []string{"trailing data"}},
		{"no key", `{"baseConfig": {"cert": "file:///a"}}`, []string{"baseConfig: cert and key are required"}},
		{"relative file", `{"baseConfig": {"cert": "file://a", "key": "file:///b"}}`, []string{"baseConfig.cert", "absolute path"}},
		{"bad base64", `{"baseConfig": {"cert": "file:///a", "key": "base64://%%%"}}`, []string{"baseConfig.key", "not valid base64"}},
		{"plain text", `{"baseConfig": {"cert": "file:///a", "key": "secret-text"}}`, []string{"baseConfig.key", "PEM data"}},
		{"bad version", `{"baseConfig": {` + okCert + `, "minVersion": "TLSv1.1"}}`, []string{"baseConfig.minVersion must be TLSv1.2 or TLSv1.3"}},
		{"min above max", `{"baseConfig": {` + okCert + `, "minVersion": "TLSv1.3", "maxVersion": "TLSv1.2"}}`, []string{"baseConfig: minVersion TLSv1.3 is above maxVersion TLSv1.2"}},
		{"cert array", `{"baseConfig": {"cert": ["file:///a"], "key": "file:///b"}}`, []string{"baseConfig.cert: must be one string; an array is not accepted"}},
		{"key array", `{"SNIConfig": {"a.example": {"cert": "file:///a", "key": ["file:///b"]}}}`, []string{"SNIConfig.a.example.key: must be one string; an array is not accepted"}},
		{"ca number", `{"baseConfig": {` + okCert + `, "ca": 1}}`, []string{"baseConfig.ca: must be a string or an array of strings"}},
		{"ca empty array", `{"baseConfig": {` + okCert + `, "ca": []}}`, []string{"baseConfig.ca: the array is empty"}},
		{"ca bad item", `{"baseConfig": {` + okCert + `, "ca": ["file:///a", "text"]}}`, []string{"baseConfig.ca[1]", "PEM data"}},
		{"bool type", `{"baseConfig": {` + okCert + `, "requestCert": "yes"}}`, []string{"baseConfig.requestCert: must be true or false"}},
		{"case base", `{"BaseConfig": {` + okCert + `}}`, []string{"BaseConfig: the case of the key differs from the accepted key baseConfig"}},
		{"case sni", `{"sniConfig": {}}`, []string{"sniConfig: the case of the key differs from the accepted key SNIConfig"}},
		{"case cert", `{"baseConfig": {"Cert": "file:///a", "key": "file:///b"}}`, []string{"baseConfig.Cert: the case of the key differs from the accepted key cert"}},
		{"case in sni entry", `{"SNIConfig": {"a.example": {` + okCert + `, "RequestCert": true}}}`, []string{"SNIConfig.a.example.RequestCert", "accepted key requestCert"}},
		{"case pfx", `{"SNIConfig": {"a.example": {` + okCert + `, "PFX": "x"}}}`, []string{"SNIConfig.a.example.PFX: unknown field"}},
		{"duplicate key", `{"baseConfig": {` + okCert + `, "cert": "file:///c"}}`, []string{"baseConfig.cert: the key occurs twice"}},
		{"sni star", `{"SNIConfig": {"*": {` + okCert + `}}}`, []string{"SNIConfig.*", "wildcard"}},
		{"sni wildcard", `{"SNIConfig": {"*.example": {` + okCert + `}}}`, []string{"SNIConfig.*.example", "wildcard"}},
		{"sni empty", `{"SNIConfig": {"": {` + okCert + `}}}`, []string{"empty server name"}},
		{"sni bad name", `{"SNIConfig": {"a_b.example": {` + okCert + `}}}`, []string{"SNIConfig.a_b.example", "not an exact DNS name"}},
		{"sni trailing dot", `{"SNIConfig": {"a.example.": {` + okCert + `}}}`, []string{"not an exact DNS name"}},
		{"sni hyphen", `{"SNIConfig": {"-a.example": {` + okCert + `}}}`, []string{"not an exact DNS name"}},
		{"sni duplicate", `{"SNIConfig": {"a.example": {` + okCert + `}, "A.EXAMPLE": {` + okCert + `}}}`, []string{"SNIConfig.A.EXAMPLE", "equal to the name \"a.example\""}},
		{"sni exact duplicate", `{"SNIConfig": {"a.example": {` + okCert + `}, "a.example": {` + okCert + `}}}`, []string{"SNIConfig.a.example: the key occurs twice"}},
	}
	for _, k := range nodeTLSKeys {
		cases = append(cases,
			tc{"top " + k, `{"baseConfig": {` + okCert + `}, "` + k + `": "x"}`, []string{k + ": unknown field"}},
			tc{"base " + k, `{"baseConfig": {` + okCert + `, "` + k + `": "x"}}`, []string{"baseConfig." + k + ": unknown field"}},
			tc{"sni " + k, `{"SNIConfig": {"a.example": {` + okCert + `, "` + k + `": "x"}}}`, []string{"SNIConfig.a.example." + k + ": unknown field"}},
		)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _, err := ParseServerHTTPSConfig([]byte(c.json), false)
			if c.want == nil {
				if err != nil || got == nil {
					t.Fatalf("error %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("no error")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not contain %q", err, w)
				}
			}
			// The error never holds a value (Spec 11.3.2): the key values
			// of the cases are file:// paths, "x" and base64 data.
			for _, secret := range []string{"secret-text", "%%%", "/tls/tls.key"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("error %q holds the value %q", err, secret)
				}
			}
		})
	}
}

// TestUT22ServerValues: the parsed values (Spec 11.8.2): ca as one string or
// an array, SNIConfig names kept as written, rejectUnauthorized a plain
// bool (requestCert alone: an optional client certificate, critic C-4), and
// the file:// rule of PLUMBLINE_SERVER_HTTPS_CONFIG.
func TestUT22ServerValues(t *testing.T) {
	c, w, err := ParseServerHTTPSConfig([]byte(`{"baseConfig": {`+okCert+`, "ca": "file:///ca"}, "SNIConfig": {"A.example": {`+okCert+`, "ca": ["file:///c1", "file:///c2"], "requestCert": true}}}`), true)
	if err != nil || len(w) != 0 {
		t.Fatalf("%v %v", err, w)
	}
	if !slices.Equal(c.BaseConfig.CA, []string{"file:///ca"}) || c.BaseConfig.Key != "file:///tls/tls.key" {
		t.Errorf("baseConfig %+v", c.BaseConfig)
	}
	sni, ok := c.SNIConfig["A.example"]
	if !ok || !slices.Equal(sni.CA, []string{"file:///c1", "file:///c2"}) || !sni.RequestCert || sni.RejectUnauthorized {
		t.Errorf("SNIConfig %+v", c.SNIConfig)
	}
	for _, key := range []string{"base64://AAAA", "-----BEGIN EC PRIVATE KEY-----\\nAA\\n-----END EC PRIVATE KEY-----"} {
		_, _, err := ParseServerHTTPSConfig([]byte(`{"SNIConfig": {"a.example": {"cert": "file:///a", "key": "`+key+`"}}}`), true)
		if err == nil || !strings.Contains(err.Error(), "SNIConfig.a.example.key must be a file:// value in PLUMBLINE_SERVER_HTTPS_CONFIG") {
			t.Errorf("env key %q: %v", key[:9], err)
		}
		if _, _, err := ParseServerHTTPSConfig([]byte(`{"SNIConfig": {"a.example": {"cert": "file:///a", "key": "`+key+`"}}}`), false); err != nil {
			t.Errorf("file key %q: %v", key[:9], err)
		}
	}
}

// TestUT22RejectWithoutRequest: Spec 11.8.2: "rejectUnauthorized without
// requestCert has no effect. The role logs one warning at the start, so that
// an EE file still works."
func TestUT22RejectWithoutRequest(t *testing.T) {
	c, w, err := ParseServerHTTPSConfig([]byte(`{"baseConfig": {`+okCert+`, "rejectUnauthorized": true}, "SNIConfig": {"a.example": {`+okCert+`, "rejectUnauthorized": true, "requestCert": true}}}`), false)
	if err != nil || c == nil {
		t.Fatal(err)
	}
	if len(w) != 1 || !strings.Contains(w[0], "baseConfig: rejectUnauthorized without requestCert has no effect") {
		t.Errorf("warnings %q", w)
	}
	// The loader gives it as a start warning of the api role.
	f := newFixture(RoleAPI, minimalYAML)
	f.env[EnvServerHTTPSConfig] = `{"baseConfig": {` + okCert + `, "rejectUnauthorized": true}}`
	cfg, problems := f.load()
	if cfg == nil || Err(problems) != nil || cfg.Process.ServerHTTPS == nil {
		t.Fatalf("load: %v", problems)
	}
	if ws := Warnings(problems); len(ws) != 1 || ws[0].Path != EnvServerHTTPSConfig || !strings.Contains(ws[0].Message, "no effect") {
		t.Errorf("warnings %v", ws)
	}
}

// TestUT22ServerEnvRoles: Spec 9.3: PLUMBLINE_SERVER_HTTPS_CONFIG is a
// variable of the webhook and api roles. The other roles do not parse it
// (a bad value does not stop them) and give one warning.
func TestUT22ServerEnvRoles(t *testing.T) {
	for _, role := range []Role{RoleWebhook, RoleAPI} {
		f := newFixture(role, minimalYAML)
		f.env[EnvServerHTTPSConfig] = `{"baseConfig": {"pfx": "x"}}`
		f.wantOneProblem(t, EnvServerHTTPSConfig, "baseConfig.pfx: unknown field")
	}
	for _, role := range []Role{RoleController, RoleDepotHTTP} {
		f := newFixture(role, minimalYAML)
		f.env[EnvServerHTTPSConfig] = `{"baseConfig": {"pfx": "x"}}`
		cfg, problems := f.load()
		if cfg == nil || Err(problems) != nil {
			t.Fatalf("%s: %v", role, problems)
		}
		if cfg.Process.ServerHTTPS != nil {
			t.Errorf("%s parsed the server configuration", role)
		}
		if ws := Warnings(problems); len(ws) != 1 || ws[0].Path != EnvServerHTTPSConfig || !strings.Contains(ws[0].Message, "webhook and api") {
			t.Errorf("%s warnings %v", role, ws)
		}
	}
}

// TestUT22ClientParse is UT-22 for the client HTTPS options (Spec 11.8.3):
// ca adds to the system roots (a string or an array), replaceSystemCAs needs
// ca, rejectUnauthorized can only be true (EE-235), passphrase and pfx are
// refused, the key case is exact, and the key of the environment form is a
// file:// value (ADR-038).
func TestUT22ClientParse(t *testing.T) {
	for _, c := range []struct {
		name, json string
		env        bool
		want       string
	}{
		{"empty", `{}`, false, ""},
		{"ca", `{"ca": "file:///ca"}`, false, ""},
		{"ca array", `{"ca": ["file:///ca1", "file:///ca2"], "replaceSystemCAs": true}`, false, ""},
		{"mtls", `{"cert": "file:///c", "key": "file:///k", "rejectUnauthorized": true}`, true, ""},
		{"inline key in file", `{"cert": "file:///c", "key": "base64://AAAA"}`, false, ""},
		{"inline key in env", `{"cert": "file:///c", "key": "base64://AAAA"}`, true, "key must be a file:// value in PLUMBLINE_CLIENT_HTTPS_CONFIG"},
		{"reject false", `{"rejectUnauthorized": false}`, false, "EE-235"},
		{"replace without ca", `{"replaceSystemCAs": true}`, false, "replaceSystemCAs needs ca"},
		{"cert alone", `{"cert": "file:///c"}`, false, "cert and key go together"},
		{"passphrase", `{"passphrase": "x"}`, false, "passphrase: unknown field"},
		{"pfx", `{"pfx": "x"}`, false, "pfx: unknown field"},
		{"case", `{"CA": "file:///ca"}`, false, "CA: the case of the key differs from the accepted key ca"},
		{"case replace", `{"replaceSystemCas": true, "ca": "file:///ca"}`, false, "accepted key replaceSystemCAs"},
		{"cert array", `{"cert": ["file:///c"], "key": "file:///k"}`, false, "cert: must be one string"},
		{"bad ca", `{"ca": ["file:///a", "plain"]}`, false, "ca[1]: must be PEM data"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := ParseClientHTTPSConfig([]byte(c.json), c.env)
			if c.want == "" {
				if err != nil || got == nil {
					t.Fatalf("error %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want %q", err, c.want)
			}
		})
	}
	c, err := ParseClientHTTPSConfig([]byte(`{"ca": ["file:///ca1", "file:///ca2"], "replaceSystemCAs": true, "rejectUnauthorized": true}`), false)
	if err != nil || !slices.Equal(c.CA, []string{"file:///ca1", "file:///ca2"}) || !c.ReplaceSystemCAs || c.RejectUnauthorized == nil || !*c.RejectUnauthorized {
		t.Errorf("parsed %+v %v", c, err)
	}
}
