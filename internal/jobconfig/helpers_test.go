package jobconfig

import (
	"io/fs"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
)

// memFS is a file map for config.LoadWith and New.
type memFS map[string]string

func (m memFS) read(p string) ([]byte, error) {
	s, ok := m[p]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}
	return []byte(s), nil
}

const (
	testImage   = "ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	hostRulesFn = "/etc/plumbline/secrets/tenants/coderpunch/host-rules.json"
	ghcrToken   = "ghp_readonlyGHCRtoken0123456789"
	testJobID   = model.JobID("0f8fad5b-d9cb-469f-a165-70867728950e")
)

// baseYAML is the file of Spec 9.7 cut down to the keys of this package.
const baseYAML = `schemaVersion: 1
platform:
  type: github
  endpoint: https://api.github.com/
github:
  appId: 123456
tenants:
  - id: coderpunch
    orgs: [coderpunch]
    hostRulesFile: ` + hostRulesFn + `
pools:
  - name: default
    class: m
    image: ` + testImage + `
limits:
  clusterMaxJobs: 6
`

// baseFiles are the tenant files of baseYAML.
func baseFiles() memFS {
	return memFS{hostRulesFn: `[{"matchHost":"ghcr.io","username":"coderpunch-owner","password":"` + ghcrToken + `"}]`}
}

// load loads yaml with the loader of internal/config and returns a Builder.
func load(t *testing.T, yaml string, files memFS) *Builder {
	t.Helper()
	files["/etc/plumbline/config.yaml"] = yaml
	cfg, problems := config.LoadWith("/etc/plumbline/config.yaml", config.Options{
		Role:     config.RoleCheck,
		Getenv:   func(string) string { return "" },
		Environ:  []string{},
		ReadFile: files.read,
	})
	if cfg == nil {
		t.Fatalf("config load: %v", problems)
	}
	b, err := New(cfg, files.read)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// githubPlatform is the platform configuration of the GitHub adapter for
// the bot of Spec 5.4.1.
func githubPlatform() platform.JobPlatformConfig {
	return platform.JobPlatformConfig{
		Platform:  "github",
		Endpoint:  "https://api.github.com/",
		Username:  "coderpunch-plumbline[bot]",
		GitAuthor: "coderpunch-plumbline[bot] <BOT_USER_ID+coderpunch-plumbline[bot]@users.noreply.github.com>",
	}
}
