package config

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// TestDiskFilterLoad: each entry of limits.diskUsage.filter is checked at
// load, so a bad entry stops the start with one problem line (Spec 9.2
// limits.diskUsage.filter, Spec 5.3.5, Spec 9.8, FR-CFG-002, UT-01).
func TestDiskFilterLoad(t *testing.T) {
	good := []string{"/dev/**", "/dev/vd*", "/dev/vd[ab]", "/dev/sd[!a]", "tmpfs?", "overlay", `^/dev/vd[a-z]+$`, `^/dev/(vd|sd)[a-z]$`,
		`^/dev/nvme[0-9]{1,2}n1$`, `^/dev/mapper/[[:alnum:]_-]+$`, `^overlay\.x$`, `^a{2,}$`}
	for _, g := range good {
		newFixture(RoleController, minimalYAML+"limits: {diskUsage: {filter: ['"+g+"']}}\n").mustLoad(t)
	}
	for _, c := range []struct{ entry, text string }{
		{"^/dev/(vd", "not a valid filter"},
		{"/dev/[z-a]", "not a valid filter"},
		{"", "empty entry"},
		{"/dev/my disk", "white space"},
		{"/dev/a\tb", "white space"},
		{`^/dev/vd\d`, "an escape other than"},
		{`^/dev/\w+`, "an escape other than"},
		{`^/dev/[\d]`, "a backslash inside [...]"},
		{`^/dev/[[=a=]]`, "[= or [."},
		{`^(?i)/dev/vd`, "(?"},
		{`^/dev/(?:vd|sd)`, "(?"},
		{`^/dev/vd.*?$`, "a lazy quantifier"},
		{`^/dev/vd.{1,3}?$`, "a lazy quantifier"},
		{`^/dev/vd{,3}`, "does not start an interval"},
		{`^/dev/vd{x}`, "does not start an interval"},
		{`/dev/vd\*`, "a glob cannot hold a backslash"},
		{"/dev/@(vda|vdb)", "extended bash pattern"},
		{"/dev/!(vda)", "extended bash pattern"},
	} {
		t.Run(c.entry, func(t *testing.T) {
			f := newFixture(RoleController, minimalYAML+"limits: {diskUsage: {filter: [\"/dev/**\", "+yamlQuote(c.entry)+"]}}\n")
			f.wantOneProblem(t, "limits.diskUsage.filter[1]", c.text)
		})
	}
}

func yamlQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\t", `\t`).Replace(s) + `"`
}

// TestDiskFilterParity: for each entry that the load accepts, the wrapper
// test in bash and the RE2 rule of plumbline-api give the same result
// (Spec 5.3.5: "applies the same rule").
func TestDiskFilterParity(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not found")
	}
	entries := []string{"/dev/**", "/dev/vd*", "/dev/vd[ab]", "/dev/sd[!a]", "tmpfs?", "overlay", "*", `^/dev/vd[a-z]+$`,
		`^/dev/(vd|sd)[a-z]$`, `^/dev/nvme[0-9]{1,2}n1$`, `^/dev/mapper/[[:alnum:]_-]+$`, `^overlay\.x$`, `^/dev/vd`, `^[^/]`}
	sources := []string{"/dev/vda", "/dev/vdb", "/dev/vdc", "/dev/sda", "/dev/sdb", "/dev/vd", "tmpfs", "tmpfs1", "overlay", "overlay.x",
		"overlayax", "/dev/nvme0n1", "/dev/nvme12n1", "/dev/nvme123n1", "/dev/mapper/vg-root_1", "/dev/mapper/a.b", "/dev/sub/vda"}
	for _, e := range entries {
		if err := CheckDiskFilter(e); err != nil {
			t.Fatalf("%q: %v", e, err)
		}
		re := regexp.MustCompile(DiskFilterExpr(e))
		for _, src := range sources {
			// The test of plumbline-job.sh step 6.
			script := `f="$1"; src="$2"; if [[ "$f" == ^* ]]; then [[ "$src" =~ $f ]]; else [[ "$src" == $f ]]; fi`
			err := exec.Command(bash, "-c", script, "probe", e, src).Run()
			if inBash := err == nil; inBash != re.MatchString(src) {
				t.Errorf("filter %q, source %q: bash %v, RE2 %v", e, src, inBash, !inBash)
			}
		}
	}
}
