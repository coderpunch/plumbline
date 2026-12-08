package config

import (
	"slices"
	"strings"
	"testing"
)

// m4UIFixture is a valid api-role fixture with the gateway mode and the two
// key files (CHK-11); yaml replaces the ui section.
func m4UIFixture(yaml string) *fixture {
	return with(newFixture(RoleAPI, minimalYAML+yaml), func(f *fixture) {
		f.files["/etc/plumbline/secrets/ui/session-key"] = hexKey + "\n"
		f.files["/etc/plumbline/secrets/ui/encryption-key"] = hexKey + "\n"
	})
}

func m4Gateway(extra string) string {
	return "ui:\n  signInModes: [gateway]\n  publicUrl: https://plumbline.example.com\n" +
		"  gateway: {issuerUrl: \"https://auth.example.com/realms/x\", audience: plumbline" + extra + "}\n"
}

// TestCHK11PublicURLOrigin is UT-01 for the CHK-11 addition of M4 Q-37:
// ui.publicUrl is an origin, without a path other than /, a query or a
// fragment (one problem line each).
func TestCHK11PublicURLOrigin(t *testing.T) {
	pub := func(v string) *fixture {
		return m4UIFixture(strings.Replace(m4Gateway(""), "https://plumbline.example.com", v, 1))
	}
	runChk(t, "CHK-11", []chkCase{
		{"path", pub("https://plumbline.example.com:8443"), pub("https://plumbline.example.com/plumbline"), "ui.publicUrl", "must be an origin"},
		{"query", pub("https://plumbline.example.com/"), pub("\"https://plumbline.example.com/?a=1\""), "ui.publicUrl", "must be an origin"},
		{"empty query", nil, pub("\"https://plumbline.example.com?\""), "ui.publicUrl", "must be an origin"},
		{"fragment", nil, pub("\"https://plumbline.example.com/#x\""), "ui.publicUrl", "must be an origin"},
	})
}

// TestCHK11SignOutPath is UT-01 for the CHK-11 addition of the M4 plan
// (Section 2.4): ui.gateway.signOutPath is an absolute path or an https://
// URL; http:// only with PLUMBLINE_DEV_MODE (Spec 8.5, Spec 8.7).
func TestCHK11SignOutPath(t *testing.T) {
	sop := func(v string) *fixture { return m4UIFixture(m4Gateway(", signOutPath: \"" + v + "\"")) }
	runChk(t, "CHK-11", []chkCase{
		{"relative", sop("/oauth2/sign_out"), sop("oauth2/sign_out"), "ui.gateway.signOutPath", "absolute path"},
		{"protocol-relative", sop("https://auth.example.com/logout"), sop("//evil.example.com/x"), "ui.gateway.signOutPath", "absolute path"},
		{"http", nil, sop("http://auth.example.com/logout"), "ui.gateway.signOutPath", "PLUMBLINE_DEV_MODE"},
		{"other scheme", nil, sop("javascript:alert(1)"), "ui.gateway.signOutPath", "absolute path"},
		{"backslash", nil, sop("/\\\\evil.example.com"), "ui.gateway.signOutPath", "absolute path"},
		{"user info", nil, sop("https://u@auth.example.com/logout"), "ui.gateway.signOutPath", "absolute path"},
	})
	f := sop("http://auth.example.com/logout")
	f.env["PLUMBLINE_DEV_MODE"] = "true"
	f.mustLoad(t)
	// The default /oauth2/sign_out passes (Spec 8.5).
	m4UIFixture(m4Gateway("")).mustLoad(t)
}

// TestCHK11IDTokenHeaderNotAuthorization is UT-01 for CHK-11 (Spec 9.8):
// ui.gateway.idTokenHeader must not be Authorization (compared without
// regard to case). UI paths ignore the Authorization header (Spec 8.1),
// and in that header Envoy sends "Bearer <token>", not the raw token of
// the mode gateway (Spec 8.5).
func TestCHK11IDTokenHeaderNotAuthorization(t *testing.T) {
	hdr := func(v string) *fixture { return m4UIFixture(m4Gateway(", idTokenHeader: " + v)) }
	runChk(t, "CHK-11", []chkCase{
		{"Authorization", hdr("X-Oidc-Id-Token"), hdr("Authorization"), "ui.gateway.idTokenHeader", "Spec 8.1"},
		{"authorization", hdr("X-Authorization"), hdr("authorization"), "ui.gateway.idTokenHeader", "Spec 8.5"},
		{"AUTHORIZATION", nil, hdr("AUTHORIZATION"), "ui.gateway.idTokenHeader", "Authorization"},
	})
}

// TestCHK12FormActionNone is UT-01 for the CHK-12 addition of M4 Q-38:
// ui.csp.formAction must not contain 'none' while ui.signInModes is not
// empty; with the UI off, the value does not matter.
func TestCHK12FormActionNone(t *testing.T) {
	fa := func(modes bool, v string) *fixture {
		y := "ui:\n  csp: {formAction: \"" + v + "\"}\n"
		if modes {
			return m4UIFixture(m4Gateway("") + "  csp: {formAction: \"" + v + "\"}\n")
		}
		return newFixture(RoleController, minimalYAML+y)
	}
	runChk(t, "CHK-12", []chkCase{
		{"none with a mode", fa(false, "'none'"), fa(true, "'none'"), "ui.csp.formAction", "must not contain 'none'"},
		// CSP keyword sources are ASCII case-insensitive (Spec 8.7).
		{"NONE with a mode", fa(false, "'NONE'"), fa(true, "'self' 'None'"), "ui.csp.formAction", "must not contain 'none'"},
	})
}

// TestCHK12CLIDocsTemplate is UT-01 for the CHK-12 addition of M4 Q-65:
// ui.cliDocsUrlTemplate starts with https:// and contains {version}
// (Spec 8.6 About page).
func TestCHK12CLIDocsTemplate(t *testing.T) {
	tpl := func(v string) *fixture {
		return newFixture(RoleController, minimalYAML+"ui:\n  cliDocsUrlTemplate: \""+v+"\"\n")
	}
	runChk(t, "CHK-12", []chkCase{
		{"http", tpl("https://docs.example.com/{version}/usage"), tpl("http://docs.example.com/{version}"), "ui.cliDocsUrlTemplate", "https://"},
		{"no version", nil, tpl("https://docs.example.com/latest"), "ui.cliDocsUrlTemplate", "{version}"},
	})
	if got := newFixture(RoleController, minimalYAML).mustLoad(t).UI.CLIDocsURLTemplate; got != "https://github.com/renovatebot/renovate/tree/{version}/docs/usage" {
		t.Fatalf("default = %q", got)
	}
}

// TestCAEnvNamesInLayers is UT-01 and ST-17 for M4 Q-83 (Spec 11.8.3,
// FR-JOBCFG-008): a layer that sets one of the five CA names of the
// wrapper (Spec 5.3, ADR-027) in customEnvVariables, env or processEnv
// stops the start, as a TLS-off name does (TestST17TLSOffInLayers runs
// each name of TLSOffEnvNames, the added package-manager switches too).
func TestCAEnvNamesInLayers(t *testing.T) {
	if len(CAEnvNames) != 5 {
		t.Fatalf("CAEnvNames = %v", CAEnvNames)
	}
	for _, name := range CAEnvNames {
		t.Run(name, func(t *testing.T) {
			for _, opt := range []string{"customEnvVariables", "env", "processEnv"} {
				f := newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {"+opt+": {"+name+": \"/x\"}}\n"))
				f.wantOneProblem(t, "pools[0].renovateConfig."+opt+"."+name, "ADR-027")
			}
			tenant := newFixture(RoleController, minimalYAML+"tenants: [{id: t, orgs: [o], renovateConfig: {env: {"+name+": \"/x\"}}}]\n")
			tenant.wantOneProblem(t, "tenants[0].renovateConfig.env."+name, "Spec 11.8.3")
		})
	}
}

// TestTLSOffEnvNamesList: Spec 11.8.3 (EE-235, FR-JOBCFG-008, M4 Q-83).
// TLSOffEnvNames is exactly the refused list of the spec: the two EE chart
// switches and the known switches of the package managers and tools that
// the CLI runs (Yarn 1 and Hex too, M4 round 3 TLS-R3-1; GIT_CONFIG_PARAMETERS,
// PIP_TRUSTED_HOST and UV_INSECURE_HOST, M4 round 4 R4-CFG-1).
// TestST17TLSOffInLayers loops over TLSOffEnvNames itself, so only this
// test fails when a name of the spec is missing.
func TestTLSOffEnvNamesList(t *testing.T) {
	want := []string{
		"NODE_TLS_REJECT_UNAUTHORIZED", "GIT_SSL_NO_VERIFY",
		"NPM_CONFIG_STRICT_SSL", "npm_config_strict_ssl", "YARN_ENABLE_STRICT_SSL",
		"YARN_STRICT_SSL", "PYTHONHTTPSVERIFY", "GOINSECURE", "BUNDLE_SSL_VERIFY_MODE",
		"HEX_UNSAFE_HTTPS",
		// M4 round 4 R4-CFG-1: git (GIT_CONFIG_PARAMETERS, the form of
		// `git -c`), pip (PIP_TRUSTED_HOST) and uv (UV_INSECURE_HOST).
		"GIT_CONFIG_PARAMETERS", "PIP_TRUSTED_HOST", "UV_INSECURE_HOST",
	}
	got := slices.Clone(TLSOffEnvNames)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("TLSOffEnvNames = %v, want the set %v", got, want)
	}
}

// TestTLSOffEnvNameSpellings is UT-01 and ST-17 (Spec 11.8.3,
// FR-JOBCFG-008 "no switch"): npm reads npm_config_* without regard to
// case and turns "_" into "-" in the rest of the name (@npmcli/config
// loadEnv), and Yarn 2+ lower-cases each name before it checks the prefix
// yarn_ and splits the rest at "_" and "-". So another spelling of a
// refused switch turns TLS verification off as well: the check compares
// the names without regard to case, with "-" the same as "_" in the names
// of npm and Yarn. The problem names the key as the layer spells it.
func TestTLSOffEnvNameSpellings(t *testing.T) {
	for _, name := range []string{
		"Npm_Config_Strict_Ssl", "npm_config_strict-ssl", "NPM_CONFIG_STRICT-SSL",
		"yarn_enable_strict_ssl", "Yarn_Enable_Strict_Ssl", "yarn_enable-strict-ssl",
		// Yarn 1 reads yarn_* without regard to case and turns "_" into
		// "-" (yarn@1.22.22 lib/cli.js mergeEnv), then reads strict-ssl.
		"yarn_strict_ssl", "yarn_strict-ssl", "Yarn_Strict_Ssl", "hex_unsafe_https",
		"node_tls_reject_unauthorized", "git_ssl_no_verify", "PythonHttpsVerify", "goinsecure",
		"bundle_ssl_verify_mode",
		// pip reads PIP_<OPTION> with the rest of the name lower-cased and
		// "_" turned into "-" (pip/_internal/configuration.py
		// _normalize_name), so PIP_TRUSTED-HOST is trusted-host too.
		"pip_trusted_host", "PIP_TRUSTED-HOST", "Pip_Trusted-Host",
		"uv_insecure_host", "git_config_parameters",
	} {
		t.Run(name, func(t *testing.T) {
			for _, opt := range []string{"customEnvVariables", "env", "processEnv"} {
				f := newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {"+opt+": {"+name+": \"false\"}}\n"))
				f.wantOneProblem(t, "pools[0].renovateConfig."+opt+"."+name, "EE-235")
			}
			tenant := newFixture(RoleController, minimalYAML+"tenants: [{id: t, orgs: [o], renovateConfig: {env: {"+name+": \"false\"}}}]\n")
			tenant.wantOneProblem(t, "tenants[0].renovateConfig.env."+name, "Spec 11.8.3")
		})
	}
	// Names that only look alike still pass: a hyphen outside the names of
	// npm and Yarn, and another npm setting.
	for _, name := range []string{"GIT-SSL-NO-VERIFY", "npm_config_strict_peer_deps", "NODE_OPTIONS",
		// Other pip, uv and git names (M4 round 4 R4-CFG-1).
		"PIP_INDEX_URL", "PIP_TRUSTED_HOSTS", "UV_INDEX_URL", "UV_INSECURE", "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS_X"} {
		newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {customEnvVariables: {"+name+": \"x\"}}\n")).mustLoad(t)
	}
}

// TestGitConfigKeySSLVerify is UT-01 and ST-17 (Spec 11.8.3,
// FR-JOBCFG-008 "no switch"): git 2.31 and later reads the pairs
// GIT_CONFIG_KEY_<n> and GIT_CONFIG_VALUE_<n>, so GIT_CONFIG_KEY_0 =
// http.sslVerify turns TLS verification off as GIT_SSL_NO_VERIFY does.
// The check refuses a GIT_CONFIG_KEY_<n> whose value names the key
// http.sslVerify or http.<url>.sslVerify (git compares the section and
// the variable name without regard to case). Other git keys pass.
func TestGitConfigKeySSLVerify(t *testing.T) {
	for _, v := range []string{"http.sslVerify", "HTTP.SSLVERIFY", "http.https://git.example.com/.sslVerify"} {
		t.Run(v, func(t *testing.T) {
			for _, opt := range []string{"customEnvVariables", "env", "processEnv"} {
				f := newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {"+opt+": {GIT_CONFIG_COUNT: \"1\", GIT_CONFIG_KEY_0: \""+v+"\", GIT_CONFIG_VALUE_0: \"false\"}}\n"))
				f.wantOneProblem(t, "pools[0].renovateConfig."+opt+".GIT_CONFIG_KEY_0", "EE-235")
			}
			tenant := newFixture(RoleController, minimalYAML+"tenants: [{id: t, orgs: [o], renovateConfig: {env: {git_config_key_12: \""+v+"\"}}}]\n")
			tenant.wantOneProblem(t, "tenants[0].renovateConfig.env.git_config_key_12", "Spec 11.8.3")
		})
	}
	for _, env := range []string{
		"{GIT_CONFIG_COUNT: \"1\", GIT_CONFIG_KEY_0: \"http.postBuffer\", GIT_CONFIG_VALUE_0: \"524288000\"}",
		"{GIT_CONFIG_KEY_0: \"core.sslVerify\"}",
		"{GIT_CONFIG_KEY_X: \"http.sslVerify\"}",
		"{GIT_CONFIG_VALUE_0: \"http.sslVerify\"}",
	} {
		newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {customEnvVariables: "+env+"}\n")).mustLoad(t)
	}
}

// TestGitConfigParameters is UT-01 and ST-17 (Spec 11.8.3, FR-JOBCFG-008
// "no switch", M4 round 4 R4-CFG-1): every git process reads
// GIT_CONFIG_PARAMETERS (the form in which `git -c` passes config to child
// processes), so 'http.sslVerify'='false' there has the effect of
// GIT_SSL_NO_VERIFY. The name is refused whatever its value, as the other
// names of TLSOffEnvNames are: a check of the value would have to follow
// the quoting rules of git.
func TestGitConfigParameters(t *testing.T) {
	for _, v := range []string{`'http.sslVerify'='false'`, `'HTTP.SSLVERIFY=false'`, `'core.autocrlf'='false'`} {
		t.Run(v, func(t *testing.T) {
			for _, opt := range []string{"customEnvVariables", "env", "processEnv"} {
				f := newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {"+opt+": {GIT_CONFIG_PARAMETERS: \""+v+"\"}}\n"))
				f.wantOneProblem(t, "pools[0].renovateConfig."+opt+".GIT_CONFIG_PARAMETERS", "EE-235")
			}
			rule := newFixture(RoleController, minimalYAML+"repositoryRules: [{match: [a/b], renovateConfig: {env: {GIT_CONFIG_PARAMETERS: \""+v+"\"}}}]\n")
			rule.wantOneProblem(t, "repositoryRules[0].renovateConfig.env.GIT_CONFIG_PARAMETERS", "Spec 11.8.3")
		})
	}
}

// TestEE192WebUISettings is UT-01 for EE-192 and Appendix C.13 of Spec
// 9.4 (FR-UI-013): each MEND_RNV_* row of the Web UI maps to the Plumbline
// key and environment name of the table, the default of the key is the EE
// default of Spec 8.6 "Settings", and the environment name sets the key.
// The rows "Not applicable" have no Plumbline name.
func TestEE192WebUISettings(t *testing.T) {
	for _, row := range []struct {
		mend, key, env, def, set, want string
	}{
		{"MEND_RNV_GITHUB_CLIENT_ID", "ui.github.clientId", "PLUMBLINE_UI_GITHUB_CLIENT_ID", "", "Iv1.abc", "Iv1.abc"},
		{"MEND_RNV_GITHUB_CLIENT_SECRET", "ui.github.clientSecretFile", "PLUMBLINE_UI_GITHUB_CLIENT_SECRET_FILE", "/etc/plumbline/secrets/github-oauth/client-secret", "/run/s", "/run/s"},
		{"MEND_RNV_GITHUB_REDIRECT_URI", "ui.github.redirectUri", "PLUMBLINE_UI_GITHUB_REDIRECT_URI", "", "https://x.example.com/oauth/github/callback", "https://x.example.com/oauth/github/callback"},
		{"MEND_RNV_UI_ENABLE_ALTERNATIVE_AVATARS", "ui.enableAlternativeAvatars", "PLUMBLINE_UI_ENABLE_ALTERNATIVE_AVATARS", "false", "true", "true"},
		{"MEND_RNV_HTTPS_ENABLED", "server.httpsConfigFile", "PLUMBLINE_SERVER_HTTPS_CONFIG_PATH", "", "/etc/tls/https.json", "/etc/tls/https.json"},
		{"MEND_RNV_CERT_FILE", "server.httpsConfigFile", "PLUMBLINE_SERVER_HTTPS_CONFIG_PATH", "", "/etc/tls/https.json", "/etc/tls/https.json"},
		{"MEND_RNV_KEY_FILE", "server.httpsConfigFile", "PLUMBLINE_SERVER_HTTPS_CONFIG_PATH", "", "/etc/tls/https.json", "/etc/tls/https.json"},
		{"MEND_RNV_LISTEN_ADDR", "server.httpPort", "PLUMBLINE_SERVER_PORT", "8080", "9000", "9000"},
		{"MEND_RNV_SESSION_AGE_OVERRIDE", "ui.sessionAge", "PLUMBLINE_UI_SESSION_AGE_OVERRIDE", "12h0m0s", "1h", "1h0m0s"},
		{"MEND_RNV_PAGE_SIZE", "ui.pageSize", "PLUMBLINE_UI_PAGE_SIZE", "20", "50", "50"},
		{"MEND_RNV_UI_ENABLE_RUN_JOB", "ui.enableRunJob", "PLUMBLINE_UI_ENABLE_RUN_JOB", "true", "false", "false"},
		{"MEND_RNV_CSP_FORM_ACTION", "ui.csp.formAction", "PLUMBLINE_UI_CSP_FORM_ACTION", "'self'", "'self' https://auth.example.com", "'self' https://auth.example.com"},
		{"MEND_RNV_CSP_CONNECT_SRC", "ui.csp.connectSrc", "PLUMBLINE_UI_CSP_CONNECT_SRC", "'self'", "'self' https://api.example.com", "'self' https://api.example.com"},
		{"MEND_RNV_CSP_IMG_SRC", "ui.csp.imgSrc", "PLUMBLINE_UI_CSP_IMG_SRC", "'self' data: https:", "'self'", "'self'"},
		{"MEND_RNV_BACKEND_ADDR", "", "", "", "", ""},
		{"MEND_RNV_BACKEND_SECRET", "", "", "", "", ""},
		{"MEND_RNV_CLIENT_CA_CERT", "", "", "", "", ""},
	} {
		t.Run(row.mend, func(t *testing.T) {
			hint, ok := mendNames[row.mend]
			if !ok {
				t.Fatalf("%s is not in the Spec 9.4 map", row.mend)
			}
			if row.key == "" {
				if !strings.HasPrefix(hint, "not applicable") {
					t.Fatalf("%s maps to %q, want not applicable", row.mend, hint)
				}
				return
			}
			if hint != row.env {
				t.Fatalf("%s maps to %q, want %s", row.mend, hint, row.env)
			}
			if got := EnvNames()[row.env]; got != row.key {
				t.Fatalf("EnvNames()[%s] = %q, want %s", row.env, got, row.key)
			}
			def := newFixture(RoleCheck, minimalYAML).mustLoad(t)
			if got := valueAt(t, def, row.key); got != row.def {
				t.Fatalf("default %s = %q, want %q", row.key, got, row.def)
			}
			f := newFixture(RoleCheck, minimalYAML)
			f.env[row.env] = row.set
			if got := valueAt(t, f.mustLoad(t), row.key); got != row.want {
				t.Fatalf("%s=%q: %s = %q, want %q", row.env, row.set, row.key, got, row.want)
			}
		})
	}
}
