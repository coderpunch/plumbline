package ui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The SEC-10 lint of the M4 plan (Section 1.5 item 5): rules of Spec 8.6
// and Spec 8.7 that hold for every file of the UI, also for the screens of
// other owners.

// templateFiles returns the templates by name.
func templateFiles(t *testing.T) map[string]string {
	t.Helper()
	files, err := fs.Glob(templateFS, "templates/*.html")
	if err != nil || len(files) == 0 {
		t.Fatalf("templates: %v %v", files, err)
	}
	out := map[string]string{}
	for _, f := range files {
		b, err := fs.ReadFile(templateFS, f)
		if err != nil {
			t.Fatal(err)
		}
		out[f] = string(b)
	}
	return out
}

var (
	scriptTagRE = regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script\s*>|<script\b`)
	// allowedScriptRE: a script from /ui/static/ by its asset name, with no
	// body (Spec 8.7: "The UI has no inline script").
	allowedScriptRE = regexp.MustCompile(`^<script( type="module")? src="\{\{asset "[a-z0-9-]+\.js"\}\}"></script>$`)
	styleTagRE      = regexp.MustCompile(`(?i)<style\b`)
	styleAttrRE     = regexp.MustCompile(`(?i)\sstyle\s*=`)
	eventAttrRE     = regexp.MustCompile(`(?i)\son[a-z]+\s*=`)
	formRE          = regexp.MustCompile(`(?is)<form\b([^>]*)>(.*?)</form\s*>`)
	assetCallRE     = regexp.MustCompile(`\{\{\s*asset\s+"([^"]+)"\s*\}\}`)
)

// lintTemplate returns the problems of one template (Spec 8.7 "Content
// Security Policy" and "CSRF"): a script that is not a static file
// without a body, <style>, a style or on* attribute, a javascript: URL, a
// form that is neither a POST with the hidden field _csrf nor a GET filter
// form without it, and an asset name without a static file.
func lintTemplate(src string) []string {
	var out []string
	for _, tag := range scriptTagRE.FindAllString(src, -1) {
		if !allowedScriptRE.MatchString(tag) {
			out = append(out, "script "+tag+" is not a static file without a body")
		}
	}
	for re, what := range map[*regexp.Regexp]string{styleTagRE: "<style>", styleAttrRE: "a style attribute", eventAttrRE: "an on* attribute"} {
		if m := re.FindString(src); m != "" {
			out = append(out, what+" ("+m+")")
		}
	}
	if strings.Contains(strings.ToLower(src), "javascript:") {
		out = append(out, "a javascript: URL")
	}
	if strings.Count(strings.ToLower(src), "<form") != len(formRE.FindAllString(src, -1)) {
		out = append(out, "a form without </form>")
	}
	for _, m := range formRE.FindAllStringSubmatch(src, -1) {
		hasToken := strings.Contains(m[2], `name="_csrf"`)
		switch {
		case strings.Contains(m[1], `method="get"`):
			// A filter form: the token never appears in a URL (Spec 8.7
			// "CSRF").
			if hasToken {
				out = append(out, "form "+m[1]+" uses method=\"get\" with the field _csrf")
			}
		case !strings.Contains(m[1], `method="post"`):
			out = append(out, "form "+m[1]+" is not method=\"post\" or method=\"get\"")
		case !strings.Contains(m[2], `<input type="hidden" name="_csrf" value="{{`):
			out = append(out, "form "+m[1]+" has no field _csrf")
		}
	}
	for _, m := range assetCallRE.FindAllStringSubmatch(src, -1) {
		if _, err := assetURL(m[1]); err != nil {
			out = append(out, err.Error())
		}
	}
	return out
}

// Spec 8.7 "Content Security Policy" and "CSRF" (supports ST-06): every
// template passes lintTemplate, and the layout has the meta tag
// csrf-token.
func TestTemplateLint(t *testing.T) {
	files := templateFiles(t)
	for name, src := range files {
		for _, p := range lintTemplate(src) {
			t.Errorf("%s: %s", name, p)
		}
	}
	// A GET filter form without the token passes.
	if p := lintTemplate(`<form method="get" action="/ui/x"><input name="q"></form>`); len(p) != 0 {
		t.Errorf("the lint refuses a GET filter form: %v", p)
	}
	if !strings.Contains(files["templates/layout.html"], `<meta name="csrf-token" content="{{.CSRFToken}}">`) {
		t.Error("the layout has no meta tag csrf-token (Spec 8.7)")
	}
	// The lint itself finds each form of a problem.
	for _, bad := range []string{
		`<script>alert(1)</script>`,
		`<script src="https://cdn.example.com/x.js"></script>`,
		`<script src="{{asset "theme.js"}}">x()</script>`,
		`<style>p{}</style>`,
		`<p style="color:red">`,
		`<a onclick="x()">`,
		`<a href="javascript:x()">`,
		`<form method="post" action="/ui/x"><button>x</button></form>`,
		`<form method="get" action="/ui/x"><input type="hidden" name="_csrf" value="{{.CSRFToken}}"></form>`,
		`<form method="post">`,
		`<form action="/ui/x"><input type="hidden" name="_csrf" value="{{.CSRFToken}}"></form>`,
		`<form method="put" action="/ui/x"><input type="hidden" name="_csrf" value="{{.CSRFToken}}"></form>`,
		`<link href="{{asset "nope.css"}}">`,
	} {
		if len(lintTemplate(bad)) == 0 {
			t.Errorf("the lint misses %q", bad)
		}
	}
}

// repoPath is a path from the repository root.
func repoPath(p string) string { return filepath.Join("..", "..", p) }

// tsFiles returns the base names without extension of the files of dir
// with ext.
func tsFiles(t *testing.T, dir, ext string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ext) {
			out = append(out, strings.TrimSuffix(e.Name(), ext))
		}
	}
	slices.Sort(out)
	return out
}

// Spec 8.6 "Technology": the repository holds the compiled JavaScript next
// to the TypeScript source; each module of web/ui/src has its output in
// internal/ui/static/js and the output has no other file (CI compiles
// again and compares the content).
func TestTypeScriptOutputSet(t *testing.T) {
	ts := tsFiles(t, repoPath("web/ui/src"), ".ts")
	js := tsFiles(t, "static/js", ".js")
	if len(ts) == 0 || !slices.Equal(ts, js) {
		t.Errorf("web/ui/src has %v, internal/ui/static/js has %v", ts, js)
	}
}

// forbiddenScriptRE are the APIs that the TypeScript modules must not use
// (Spec 8.6: "The viewer inserts each line as a text node. It never uses
// innerHTML"; Spec 8.7: no eval): HTML insertion, eval, the Function
// constructor and a timer with a string.
var forbiddenScriptRE = regexp.MustCompile(`\binnerHTML\b|\bouterHTML\b|\binsertAdjacentHTML\b|\bdocument\.write(ln)?\b|\beval\s*\(|\bnew\s+Function\b|\bset(Timeout|Interval)\s*\(\s*["'\x60]`)

// Spec 8.6 and Spec 8.7: no forbidden API in a TypeScript source or in
// its compiled output.
func TestScriptLint(t *testing.T) {
	for _, dir := range []struct{ path, ext string }{{repoPath("web/ui/src"), ".ts"}, {"static/js", ".js"}} {
		for _, name := range tsFiles(t, dir.path, dir.ext) {
			b, err := os.ReadFile(filepath.Join(dir.path, name+dir.ext))
			if err != nil {
				t.Fatal(err)
			}
			for i, line := range strings.Split(string(b), "\n") {
				code, _, _ := strings.Cut(line, "//")
				if m := forbiddenScriptRE.FindString(code); m != "" {
					t.Errorf("%s/%s%s:%d: %q", dir.path, name, dir.ext, i+1, m)
				}
			}
		}
	}
	// The scan itself finds each form.
	for _, bad := range []string{"el.innerHTML = x", "el.outerHTML=x", "el.insertAdjacentHTML('a', x)", "document.write(x)",
		"eval (x)", "new Function('x')", "setTimeout(\"x()\", 1)", "setInterval('x', 1)", "setTimeout(`x`, 1)"} {
		if !forbiddenScriptRE.MatchString(bad) {
			t.Errorf("the scan misses %q", bad)
		}
	}
	if forbiddenScriptRE.MatchString("setTimeout(() => close(), 1); el.textContent = x") {
		t.Error("the scan refuses a function timer")
	}
}

// goFiles returns the Go files (without tests) under the directories.
func goFiles(t *testing.T, dirs ...string) []string {
	t.Helper()
	var out []string
	for _, d := range dirs {
		err := filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !e.IsDir() && strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
				out = append(out, p)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// NFR-SEC-004 and Spec 8.5 (U-35: "The UI uses the service layer with the
// identity of the user, never with the server API secret"; ADR-014): no
// file of the UI or of its authentication refers to the server API secret
// or its principal. Spec 8.7 "Output": no file of the UI turns data into
// trusted HTML, JavaScript, CSS or URL content of html/template, which
// would skip the escaping by context.
func TestNoServerSecretInUI(t *testing.T) {
	forbidden := []string{"APIServerSecret", "ServerSecretPrincipal", "ServerSecret", "NewServerSecret"}
	trusted := []string{"HTML", "HTMLAttr", "JS", "JSStr", "CSS", "URL", "Srcset"}
	files := goFiles(t, ".", repoPath("internal/uiauth"))
	if len(files) < 10 {
		t.Fatalf("only %d files", len(files))
	}
	fset := token.NewFileSet()
	for _, f := range files {
		file, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		inUI := !strings.Contains(f, "uiauth")
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.Ident:
				if slices.Contains(forbidden, x.Name) {
					t.Errorf("%s: refers to %s", fset.Position(x.Pos()), x.Name)
				}
			case *ast.SelectorExpr:
				if pkg, ok := x.X.(*ast.Ident); inUI && ok && pkg.Name == "template" && slices.Contains(trusted, x.Sel.Name) {
					t.Errorf("%s: template.%s skips the escaping", fset.Position(x.Pos()), x.Sel.Name)
				}
			}
			return true
		})
	}
}
