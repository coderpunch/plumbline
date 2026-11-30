package rolebase

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// oldLogKeys maps each field name that Spec 10.6 rule 2 does not use to the
// name that it gives for the same object.
var oldLogKeys = map[string]string{
	"job":        "job_id",
	"repository": "repo",
	"delivery":   "delivery_id",
	"guid":       "delivery_id", // the X-GitHub-Delivery GUID (webhook_inbox.delivery_id)
	"task":       "task_id",
	"epoch":      "lease_epoch",
	"err":        "error",
}

// logMethods gives, for each slog method, the index of its first key.
var logMethods = map[string]int{
	"Debug": 1, "Info": 1, "Warn": 1, "Error": 1, "With": 0,
	"DebugContext": 2, "InfoContext": 2, "WarnContext": 2, "ErrorContext": 2,
}

// TestLogFieldNamesInSource (Spec 10.6 rule 2: "A line for one object adds
// the applicable fields: job_id, repo, org, tenant, pool, delivery_id,
// task_id, lease_epoch, error"): no slog call in internal/ or cmd/ names an
// object with another key. The test reads the key positions of each call:
// a string literal is a key and takes two arguments, any other argument is
// an slog.Attr and takes one.
func TestLogFieldNamesInSource(t *testing.T) {
	fset := token.NewFileSet()
	for _, root := range []string{"../../../internal", "../../../cmd"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				first, ok := logMethods[sel.Sel.Name]
				if !ok {
					return true
				}
				for i := first; i < len(call.Args); {
					lit, ok := call.Args[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						i++
						continue
					}
					key, err := strconv.Unquote(lit.Value)
					if err == nil {
						if want, bad := oldLogKeys[key]; bad && i+1 < len(call.Args) {
							t.Errorf("%s: log key %q, want %q", fset.Position(lit.Pos()), key, want)
						}
					}
					i += 2
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
