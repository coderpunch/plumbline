package controllerrole

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/coderpunch/plumbline/"

// decoderPackages parse untrusted input: job uploads and report JSON
// (ingest, jobapi), webhook payloads (inbox), and the API requests
// (restapi). The controller must not import them (ADR-013, NFR-SEC-001).
var decoderPackages = []string{
	module + "internal/ingest",
	module + "internal/jobapi",
	module + "internal/inbox",
	module + "internal/restapi",
}

// webhookDecoders are the webhook decoders of the platform adapter. The
// package internal/platform/github also holds the App client of the
// controller, so the check is on the use: no package of the controller
// refers to them.
var webhookDecoders = map[string]bool{"Mapper": true, "NewEventMapper": true}

type listedPackage struct {
	ImportPath string
	Dir        string
	GoFiles    []string
	Imports    []string
}

// TestImportBoundary is ST-15 (Spec 11.10, TM-22, TM-33): the controller
// package must not import the ingest or the webhook decoders. It lists the
// dependencies of this package with go list and fails for a decoder
// package, and for a reference to the event mapper in any package of the
// module that the controller links.
func TestImportBoundary(t *testing.T) {
	pkgs := listDeps(t, ".")
	if len(pkgs) < 10 {
		t.Fatalf("go list gave %d packages", len(pkgs))
	}
	for _, bad := range decoderPackages {
		var by []string
		for _, p := range pkgs {
			if slices.Contains(p.Imports, bad) {
				by = append(by, p.ImportPath)
			}
		}
		if len(by) > 0 {
			t.Errorf("the controller links the decoder package %s, imported by %v", bad, by)
		}
	}
	for _, use := range decoderUses(t, pkgs) {
		t.Errorf("the controller uses a webhook decoder: %s", use)
	}

	// The check sees a use: the api role maps the webhook events.
	if uses := decoderUses(t, listDeps(t, "../apirole")); len(uses) == 0 {
		t.Error("the check finds no use of the event mapper in the api role")
	}
}

// listDeps runs go list -deps -json for the package in dir.
func listDeps(t *testing.T, pkg string) []listedPackage {
	t.Helper()
	cmd := exec.Command("go", "list", "-deps", "-json", pkg)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("go list: %v: %s", err, errOut.String())
	}
	dec := json.NewDecoder(&out)
	var pkgs []listedPackage
	for {
		var p listedPackage
		if err := dec.Decode(&p); err == io.EOF {
			return pkgs
		} else if err != nil {
			t.Fatal(err)
		}
		pkgs = append(pkgs, p)
	}
}

// decoderUses returns each reference to a webhook decoder in the packages
// of the module, outside the adapter packages that define them.
func decoderUses(t *testing.T, pkgs []listedPackage) []string {
	t.Helper()
	var uses []string
	fset := token.NewFileSet()
	for _, p := range pkgs {
		if !strings.HasPrefix(p.ImportPath, module) || strings.HasSuffix(p.ImportPath, "/internal/platform/github") ||
			strings.HasSuffix(p.ImportPath, "/internal/platform") {
			continue
		}
		for _, f := range p.GoFiles {
			file, err := parser.ParseFile(fset, filepath.Join(p.Dir, f), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && webhookDecoders[sel.Sel.Name] {
					uses = append(uses, p.ImportPath+": "+fset.Position(sel.Pos()).String()+": "+sel.Sel.Name)
				}
				return true
			})
		}
	}
	return uses
}
