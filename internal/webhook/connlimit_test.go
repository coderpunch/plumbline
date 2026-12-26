package webhook_test

import (
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/server"
)

// TestConnectionLimit: each connection can hold the first 64 KiB of a body
// without the body budget (Spec 4.5.1 step 1). The memory of the role (Spec
// 10.2.5) and TestBodyMemory count 144 connections: the limit of Spec 7.1,
// and its reserve of 16 for new client addresses.
func TestConnectionLimit(t *testing.T) {
	l, err := server.ListenerLimitsFor(config.RoleWebhook, server.ListenerAPI)
	if err != nil {
		t.Fatal(err)
	}
	if n := l.Conns.Total + 16; n != 144 {
		t.Errorf("%d connections, want 144; a higher limit needs more memory for the bodies", n)
	}
}
