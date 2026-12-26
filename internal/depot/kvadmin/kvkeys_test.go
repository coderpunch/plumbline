package kvadmin

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// memory is an Admin that measures the process after each page of names: what
// the Go runtime holds, and the memory that the process does not share.
type memory struct {
	Admin
	runtime, process uint64
}

var rssAnon = regexp.MustCompile(`RssAnon:\s+(\d+) kB`)

func (m *memory) NamesPage(ctx context.Context, cursor uint64, match string, batch int) (uint64, []Name, error) {
	s := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(s)
	m.runtime = max(m.runtime, s[0].Value.Uint64()-s[1].Value.Uint64())
	if status, err := os.ReadFile("/proc/self/status"); err == nil {
		kib, _ := strconv.ParseUint(string(rssAnon.FindSubmatch(status)[1]), 10, 64)
		m.process = max(m.process, kib<<10)
	}
	return m.Admin.NamesPage(ctx, cursor, match, batch)
}

// TestKVKeysMemory (Spec 6.10 step 9, Spec 10.2.5): kv-keys runs beside the
// controller, in the same container. It counts 1,000,000 keys, and its process
// needs less than 40 MiB, with the Go runtime and all buffers. The test starts
// itself as the command.
func TestKVKeysMemory(t *testing.T) {
	const envAddr, envCA = "PLUMBLINE_TEST_KVKEYS_ADDR", "PLUMBLINE_TEST_KVKEYS_CA"
	if addr := os.Getenv(envAddr); addr != "" {
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM([]byte(os.Getenv(envCA)))
		c := New(Options{Address: addr, User: "admin", Password: "pw", RootCAs: func() (*x509.CertPool, error) { return pool, nil }})
		m := &memory{Admin: c}
		kvKeysAdmin = func(func(string) string) (Admin, func(), error) { return m, c.Close, nil }
		code := RunKVKeys(context.Background(), []string{"--domain", "d"}, os.Getenv, os.Stdout, os.Stderr)
		fmt.Printf("%d %d\n", m.runtime, m.process)
		os.Exit(code)
	}

	const keys, batch = 1_000_000, 1000
	s := newScanServer(t)
	var pages atomic.Int64
	name := "plb:d:preset-" + strings.Repeat("k", nameBytes-13)
	scan := func(w io.Writer) {
		page := pages.Add(1)
		b := bufio.NewWriterSize(w, 64<<10)
		cursor := page
		if page%(keys/batch) == 0 {
			cursor = 0
		}
		_, _ = fmt.Fprintf(b, "*2\r\n$%d\r\n%d\r\n*%d\r\n", len(strconv.FormatInt(cursor, 10)), cursor, batch)
		for i := range int64(batch) {
			_, _ = fmt.Fprintf(b, "$%d\r\n%016x%s\r\n", 16+nameBytes, page*batch+i, name)
		}
		_ = b.Flush()
	}
	s.scan.Store(&scan)

	cmd := exec.Command(os.Args[0], "-test.run=^TestKVKeysMemory$")
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	cmd.Env = append(os.Environ(), envAddr+"="+s.addr, envCA+"="+string(s.ca.pem))
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v: %s", err, errOut.String())
	}
	var held, own uint64
	count, numbers, _ := strings.Cut(out.String(), "\n")
	if _, err := fmt.Sscan(numbers, &held, &own); err != nil {
		t.Fatal(err, out.String())
	}
	const mib = 1 << 20
	t.Logf("the runtime holds %.1f MiB, the process has %.1f MiB of its own; %d pages", float64(held)/mib, float64(own)/mib, pages.Load())
	if want := fmt.Sprintf(`{"domain":"d","total":%d,"namespaces":{"preset":%d}}`, keys, keys); count != want {
		t.Errorf("output %s, want %s", count, want)
	}
	race := false
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, kv := range info.Settings {
			race = race || kv.Key == "-race" && kv.Value == "true"
		}
	}
	// The race detector needs memory of its own, which the runtime does not count.
	if held > 40*mib || own > 40*mib && !race {
		t.Errorf("the runtime holds %.1f MiB, the process has %.1f MiB of its own, want less than 40", float64(held)/mib, float64(own)/mib)
	}
}
