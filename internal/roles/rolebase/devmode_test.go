package rolebase

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestDevModeWarning: Spec 9.3 PLUMBLINE_DEV_MODE: "The process logs one
// warning each minute." The warning comes at once at the start with the dev
// mode on, then each DevModeWarnEvery (one minute); without the dev mode no
// warning comes.
func TestDevModeWarning(t *testing.T) {
	if DevModeWarnEvery != time.Minute {
		t.Errorf("DevModeWarnEvery = %v, want 1m (Spec 9.3)", DevModeWarnEvery)
	}
	for _, on := range []bool{true, false} {
		var buf lockedBuffer
		cfg := config.Defaults()
		cfg.Process.Role = config.RoleDepotHTTP
		cfg.Process.DevMode = on
		d := &Deps{Config: cfg, Log: slog.New(slog.NewJSONHandler(&buf, nil))}
		p, err := Start(d, config.RoleDepotHTTP, 1)
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for on && !strings.Contains(buf.String(), "PLUMBLINE_DEV_MODE is on") && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		p.Close()
		n := strings.Count(buf.String(), "PLUMBLINE_DEV_MODE is on")
		switch {
		case on && n != 1:
			t.Errorf("dev mode on: %d warnings, want 1 at once:\n%s", n, buf.String())
		case !on && n != 0:
			t.Errorf("dev mode off: %d warnings, want none:\n%s", n, buf.String())
		}
		if on && !strings.Contains(buf.String(), `"level":"WARN"`) {
			t.Errorf("the dev mode line is not a warning:\n%s", buf.String())
		}
	}
}
