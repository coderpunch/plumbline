package plumbline

import (
	"bytes"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/coderpunch/plumbline/api"
)

// Spec 8.6 About rules and Spec 11.10.3 items 1, 3 and 8: the binary embeds
// the MIT license of Plumbline and THIRD_PARTY_NOTICES.md for the About
// page.
func TestLegalFiles(t *testing.T) {
	if !strings.HasPrefix(License, "MIT License\n") || !strings.Contains(License, "Permission is hereby granted, free of charge") {
		t.Errorf("License is not the MIT license text: %.60q", License)
	}
	if !strings.HasPrefix(ThirdPartyNotices, "# Third-party notices") {
		t.Errorf("ThirdPartyNotices starts with %.40q", ThirdPartyNotices)
	}
}

// Spec 7.4 (the contract file has the version 1.3.0 at M4) and Spec 8.6
// About row, Spec 11.10.3 item 5: the About page shows
// THIRD_PARTY_NOTICES.md, so a version of the contract file that the notice
// names is the info.version of api/plumbline-v1.yaml.
func TestNoticeContractVersion(t *testing.T) {
	var contract struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
	}
	if err := yaml.Unmarshal([]byte(api.PlumblineV1), &contract); err != nil || contract.Info.Version == "" {
		t.Fatalf("read info.version of api/plumbline-v1.yaml: %v", err)
	}
	notice := strings.Join(strings.Fields(ThirdPartyNotices), " ")
	if !strings.Contains(notice, "`api/plumbline-v1.yaml`") {
		t.Fatal("THIRD_PARTY_NOTICES.md does not name the contract file api/plumbline-v1.yaml")
	}
	re := regexp.MustCompile("`api/plumbline-v1\\.yaml` \\(version ([^)]*)\\)")
	for _, m := range re.FindAllStringSubmatch(notice, -1) {
		if m[1] != contract.Info.Version {
			t.Errorf("THIRD_PARTY_NOTICES.md names the contract file version %s, api/plumbline-v1.yaml has %s", m[1], contract.Info.Version)
		}
	}
}

// Spec 2.8.6 and Spec 11.10.3: the table "Modules that milestone M5 adds" of
// THIRD_PARTY_NOTICES.md lists the modules that the binary links, at the
// version of go.mod, and the build tools that the notice names after it are
// not in the binary. The check uses the module list of `go list -deps` over
// ./cmd/..., which go-licenses of the CI job also reads.
func TestNoticeM5Modules(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "-f", "{{with .Module}}{{.Path}} {{.Version}}{{end}}", "./cmd/...")
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("go list: %v: %s", err, errOut.String())
	}
	linked := map[string]string{}
	for _, line := range strings.Split(out.String(), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			linked[f[0]] = f[1]
		}
	}
	if len(linked) < 20 {
		t.Fatalf("go list gave %d modules", len(linked))
	}

	const head = "Modules that milestone M5 adds"
	i := strings.Index(ThirdPartyNotices, head)
	if i < 0 {
		t.Fatalf("THIRD_PARTY_NOTICES.md has no paragraph %q", head)
	}
	section := ThirdPartyNotices[i:]
	start := strings.Index(section, "\n|")
	end := -1
	if start >= 0 {
		end = strings.Index(section[start:], "\n\n")
	}
	if end < 0 {
		t.Fatal("THIRD_PARTY_NOTICES.md has no M5 module table")
	}
	table, rest := section[start:start+end], section[start+end:]
	listed := map[string]bool{}
	for _, m := range regexp.MustCompile("(?m)^\\| `([^`]+)` \\| (\\S+) \\|").FindAllStringSubmatch(table, -1) {
		listed[m[1]] = true
		v, ok := linked[m[1]]
		switch {
		case !ok:
			t.Errorf("the M5 table lists %s, but the binary does not link it", m[1])
		case v != m[2]:
			t.Errorf("the M5 table lists %s %s, but the binary links %s", m[1], m[2], v)
		}
	}
	if len(listed) == 0 {
		t.Fatal("the M5 module table has no rows")
	}

	// The paragraph after the table names the build tools.
	tools := strings.Join(strings.Fields(rest), " ")
	j := strings.Index(tools, "are build tools")
	if j < 0 {
		t.Fatal("THIRD_PARTY_NOTICES.md names no build tools after the M5 table")
	}
	for _, m := range regexp.MustCompile("`([a-z0-9.\\-]+/[^`]+)`").FindAllStringSubmatch(tools[:j], -1) {
		for path := range linked {
			if path == m[1] || strings.HasSuffix(path, "/"+m[1]) {
				t.Errorf("THIRD_PARTY_NOTICES.md names %s as a build tool, but the binary links %s", m[1], path)
			}
		}
	}
	// The module that gqlgen/graphql/handler/extension links (M5 review).
	if ms := "github.com/go-viper/mapstructure/v2"; linked[ms] != "" && !listed[ms] {
		t.Errorf("the binary links %s, but the M5 table has no row for it", ms)
	}
}
