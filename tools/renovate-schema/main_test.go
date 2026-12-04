package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const testPin = "FROM ghcr.io/renovatebot/renovate:1.2.3@sha256:" +
	"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"

// testSchema has one option of each shape that the extract reads.
const testSchema = `{
  "x-renovate-version": "1.2.3",
  "definitions": {
    "onboarding": {"type": "boolean", "default": true, "description": "d"},
    "dryRun": {"type": ["string", "null"], "enum": ["extract", "lookup", "full"], "default": null},
    "force": {"type": "object", "$ref": "#"},
    "extends": {"oneOf": [{"type": "array"}, {"type": "string"}], "description": "x"},
    "anything": {"anyOf": [{"type": "string"}, {}]},
    "level": {"type": "integer", "enum": [1, 2]},
    "url": {"type": "string", "enum": ["<a&b>"]}
  },
  "properties": {
    "url": {"$ref": "#/definitions/url"},
    "onboarding": {"$ref": "#/definitions/onboarding"},
    "dryRun": {"$ref": "#/definitions/dryRun"},
    "force": {"$ref": "#/definitions/force"},
    "extends": {"$ref": "#/definitions/extends"},
    "anything": {"$ref": "#/definitions/anything"},
    "level": {"$ref": "#/definitions/level"}
  }
}`

// D-11, Spec 9.5 check 1: the extract keeps the types, the enum and the
// root flag of each option, sorted by name, one option per line, and
// nothing else of the schema.
func TestExtract(t *testing.T) {
	pin, err := ReadPin([]byte(testPin))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Extract([]byte(testSchema), pin)
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "notice": "` + Notice + `",
  "source": "ghcr.io/renovatebot/renovate:1.2.3@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef /usr/local/renovate/renovate-global-schema.json",
  "version": "1.2.3",
  "options": {
    "anything": {},
    "dryRun": {"types":["string","null"],"enum":["extract","lookup","full"]},
    "extends": {"types":["array","string"]},
    "force": {"types":["object"],"root":true},
    "level": {"types":["integer"],"enum":[1,2]},
    "onboarding": {"types":["boolean"]},
    "url": {"types":["string"],"enum":["<a&b>"]}
  }
}
`
	if string(got) != want {
		t.Errorf("extract:\n%s\nwant:\n%s", got, want)
	}
	if !json.Valid(got) {
		t.Error("the extract is not valid JSON")
	}
	again, err := Extract([]byte(testSchema), pin)
	if err != nil || !bytes.Equal(again, got) {
		t.Errorf("a second run gives another extract (err %v)", err)
	}
}

// D-11: the generator refuses a schema of another CLI version and a broken
// schema, so CI cannot commit the extract of a wrong image.
func TestExtractRefuses(t *testing.T) {
	pin := Pin{Version: "9.9.9", Image: "x"}
	for _, c := range []struct{ name, schema, text string }{
		{"version", testSchema, `x-renovate-version "1.2.3", the pin is "9.9.9"`},
		{"json", `{`, "renovate-global-schema.json"},
		{"empty", `{"x-renovate-version": "9.9.9"}`, "no properties"},
		{"ref", `{"x-renovate-version": "9.9.9", "properties": {"a": {"$ref": "#/definitions/a"}}}`, "no definition a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Extract([]byte(c.schema), pin); err == nil || !strings.Contains(err.Error(), c.text) {
				t.Errorf("error %v, want %q", err, c.text)
			}
		})
	}
}

// The pin is the FROM line of the job image (Spec 5.3.1, Spec 11.10.1).
func TestReadPin(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "images", "job", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := ReadPin(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.Image, "ghcr.io/renovatebot/renovate:"+p.Version+"@sha256:") {
		t.Errorf("image %q, version %q", p.Image, p.Version)
	}
	if _, err := ReadPin([]byte("FROM ghcr.io/renovatebot/renovate:1.2.3\n")); err == nil {
		t.Error("a FROM line without a digest passed")
	}
}

// testEnvJS has the shape of dist/workers/global/config/parse/env.js.
const testEnvJS = `function x() {}
const convertedExperimentalEnvVars = /* @__PURE__ */ new Map([
	["RENOVATE_X_B_NAME", { optionName: "bName" }],
	["RENOVATE_X_A_NAME", {
		optionName: "aName",
		normalizeValue: (v) => v ? "true" : v
	}]
]);
const other = new Map([["RENOVATE_X_NOT_CONVERTED", 1]]);
`

// Spec 10.4.1 and Spec 9.2: the name extract has the sorted datasource
// names of the CLI and the sorted RENOVATE_X_* names of the map
// convertedExperimentalEnvVars, and nothing of other maps.
func TestExtractNames(t *testing.T) {
	pin := Pin{Version: "1.2.3", Image: "img"}
	got, err := ExtractNames([]byte(`["npm","docker","custom","npm"]`), []byte(testEnvJS), pin)
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "notice": "` + NamesNotice + `",
  "source": "img ` + DatasourceAPI + ` ` + EnvParser + `",
  "version": "1.2.3",
  "datasources": [
    "custom",
    "docker",
    "npm"
  ],
  "convertedEnvNames": [
    "RENOVATE_X_A_NAME",
    "RENOVATE_X_B_NAME"
  ]
}
`
	if string(got) != want {
		t.Errorf("name extract:\n%s\nwant:\n%s", got, want)
	}
}

// Spec 9.2 ("The CI test of Section 9.5 checks the list at each CLI
// update"): a CLI whose env.js has no such map, or an entry of another
// shape, or no datasources, stops the generator; it never writes an empty
// or partial list.
func TestExtractNamesRefuses(t *testing.T) {
	pin := Pin{Version: "1.2.3", Image: "img"}
	for _, c := range []struct{ name, keys, env, text string }{
		{"no map", `["npm"]`, "const x = new Map([]);", "no map convertedExperimentalEnvVars"},
		{"shape", `["npm"]`, "const convertedExperimentalEnvVars = new Map([\n\t[\"RENOVATE_X_A\", \"a\"]\n]);", "another shape"},
		{"empty map", `["npm"]`, "const convertedExperimentalEnvVars = new Map([\n]);", "another shape"},
		{"no datasources", `[]`, testEnvJS, "no datasources"},
		{"keys json", `{`, testEnvJS, "datasource keys"},
		{"datasource form", `["npm","<b>"]`, testEnvJS, "unexpected form"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := ExtractNames([]byte(c.keys), []byte(c.env), pin); err == nil || !strings.Contains(err.Error(), c.text) {
				t.Errorf("error %v, want %q", err, c.text)
			}
		})
	}
}

// Spec 6.10 step 9 (M2 Q-12): the namespace extract keeps the cache
// namespaces of the CLI sorted and without repeats, with the notice and the
// pinned image.
func TestExtractNamespaces(t *testing.T) {
	pin, err := ReadPin([]byte(testPin))
	if err != nil {
		t.Fatal(err)
	}
	got, err := ExtractNamespaces([]byte(`["preset","datasource-npm:cache-provider","changelog-github-notes@v2","preset"]`), pin)
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "notice": "` + NamespacesNotice + `",
  "source": "ghcr.io/renovatebot/renovate:1.2.3@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef ` + NamespacesModule + `",
  "version": "1.2.3",
  "namespaces": [
    "changelog-github-notes@v2",
    "datasource-npm:cache-provider",
    "preset"
  ]
}
`
	if string(got) != want {
		t.Errorf("extract:\n%s\nwant:\n%s", got, want)
	}
	for _, bad := range []string{`[]`, `{}`, `["a b"]`, `[""]`, `["x*"]`} {
		if _, err := ExtractNamespaces([]byte(bad), pin); err == nil {
			t.Errorf("ExtractNamespaces(%s) works, want an error", bad)
		}
	}
}

// run reads the pinned image of the Dockerfile and writes the three extracts.
func TestRun(t *testing.T) {
	dir := t.TempDir()
	df := filepath.Join(dir, "Dockerfile")
	if err := os.WriteFile(df, []byte(testPin), 0o600); err != nil {
		t.Fatal(err)
	}
	orig := dockerRun
	t.Cleanup(func() { dockerRun = orig })
	var images []string
	dockerRun = func(img, entrypoint string, args ...string) ([]byte, error) {
		images = append(images, img)
		switch {
		case entrypoint == "cat" && slices.Equal(args, []string{SchemaFile}):
			return []byte(testSchema), nil
		case entrypoint == "cat" && slices.Equal(args, []string{EnvParser}):
			return []byte(testEnvJS), nil
		case entrypoint == "node" && slices.Contains(args, datasourceKeysScript):
			return []byte(`["npm"]`), nil
		case entrypoint == "node" && slices.Contains(args, namespacesScript):
			return []byte(`["datasource-npm:cache-provider"]`), nil
		}
		return nil, fmt.Errorf("unexpected docker run %s %v", entrypoint, args)
	}
	out := filepath.Join(dir, "extract.json")
	namesOut := filepath.Join(dir, "names.json")
	nsOut := filepath.Join(dir, "namespaces.json")
	var stderr bytes.Buffer
	if code := run([]string{"-dockerfile", df, "-out", out, "-names-out", namesOut, "-namespaces-out", nsOut}, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if len(images) != 4 {
		t.Errorf("%d docker runs, want 4", len(images))
	}
	for _, image := range images {
		if !strings.HasSuffix(image, "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef") {
			t.Errorf("read the image %q, want the pinned digest", image)
		}
	}
	for _, f := range []string{out, namesOut, nsOut} {
		if b, err := os.ReadFile(f); err != nil || !json.Valid(b) {
			t.Errorf("output %s: %v", f, err)
		}
	}
	dockerRun = func(string, string, ...string) ([]byte, error) { return nil, errors.New("no docker") }
	if code := run([]string{"-dockerfile", df, "-out", out, "-names-out", namesOut, "-namespaces-out", nsOut}, &stderr); code != 1 {
		t.Errorf("exit %d without the image, want 1", code)
	}
	if code := run([]string{"extra"}, &stderr); code != 2 {
		t.Errorf("exit %d for a usage error, want 2", code)
	}
}

// D-11: THIRD_PARTY_NOTICES.md names the source, the CLI version and the
// license of the extract; it names the image of the pin.
func TestNoticesNamePin(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "images", "job", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := ReadPin(raw)
	if err != nil {
		t.Fatal(err)
	}
	notices, err := os.ReadFile(filepath.Join("..", "..", "THIRD_PARTY_NOTICES.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"`" + p.Image + "`", "version " + p.Version, "AGPL-3.0-only", "internal/config/renovate/global-schema-extract.json", "internal/config/renovate/cli-names-extract.json"} {
		if !strings.Contains(string(notices), want) {
			t.Errorf("THIRD_PARTY_NOTICES.md does not name %q", want)
		}
	}
}
