package httpcache

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

// TestImportBoundary is Spec 9.3 and Spec 10.4.2: depot-http has no
// database connection and no platform client. The cache package links no
// database driver, no store or queue package and no platform adapter
// (internal/platform/<adapter>; the configuration links the platform
// interfaces only).
func TestImportBoundary(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", ".")
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("go list: %v: %s", err, errOut.String())
	}
	deps := strings.Fields(out.String())
	if len(deps) < 10 {
		t.Fatalf("go list gave %d packages", len(deps))
	}
	const module = "github.com/coderpunch/plumbline/internal/"
	for _, d := range deps {
		for _, bad := range []string{"github.com/jackc/pgx", module + "store", module + "queue", module + "platform/github",
			module + "jobapi", module + "restapi", module + "roles"} {
			if d == bad || strings.HasPrefix(d, bad+"/") {
				t.Errorf("httpcache links %s", d)
			}
		}
	}
}
