package kvadmin

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"runtime/debug"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// KVKeysTimeout bounds the key count of `plumbline depot kv-keys`. Design
// choice: Spec 6.10 gives no value; the 10 million small keys that fit into
// 1 GiB need about 8 minutes.
const KVKeysTimeout = 10 * time.Minute

// kvKeysGCPercent is the GC percent of the command (Spec 6.10 step 9). It runs
// beside the controller, in the 52 MiB of the container above the soft limit
// of the controller (Spec 10.2.5).
const kvKeysGCPercent = 20

// kvKeysAdmin opens the admin connection of the controller from its
// configuration (the file of PLUMBLINE_CONFIG_FILE and the environment, role
// controller). The tests replace it.
var kvKeysAdmin = func(getenv func(string) string) (Admin, func(), error) {
	cfg, problems := config.Load(config.ConfigPath(getenv), getenv, config.RoleController)
	if err := config.Err(problems); err != nil {
		return nil, nil, err
	}
	if !cfg.Depot.KV.Enabled {
		return nil, nil, errors.New("depot.kv.enabled is false: the controller has no depot-kv connection")
	}
	o, err := ConfigOptions(cfg, nil)
	if err != nil {
		return nil, nil, err
	}
	c := New(o)
	return c, c.Close, nil
}

// RunKVKeys is the command `plumbline depot kv-keys --domain <domainId>`
// (Spec 6.10 step 9, design choice M2 Q-12): args are the arguments after
// "kv-keys". It runs in the controller Pod, opens the admin connection of
// the controller, reads the key names and prints one JSON object (KeyCount)
// with the count of each namespace. It reads no value. Exit codes: 0
// printed, 1 error, 2 wrong command line.
func RunKVKeys(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plumbline depot kv-keys", flag.ContinueOnError)
	fs.SetOutput(stderr)
	domain := fs.String("domain", "", "the trust domain ID (Spec 6.3)")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || *domain == "" {
		_, _ = fmt.Fprintln(stderr, "usage: plumbline depot kv-keys --domain <domainId>")
		return 2
	}
	admin, closeFn, err := kvKeysAdmin(getenv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "depot kv-keys:", err)
		return 1
	}
	defer closeFn()
	defer debug.SetGCPercent(debug.SetGCPercent(kvKeysGCPercent))
	ctx, cancel := context.WithTimeout(ctx, KVKeysTimeout)
	defer cancel()
	count, err := CountNamespaces(ctx, admin, *domain)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "depot kv-keys:", err)
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(count); err != nil {
		_, _ = fmt.Fprintln(stderr, "depot kv-keys:", err)
		return 1
	}
	return 0
}
