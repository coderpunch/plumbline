package kvadmin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/jobconfig"
)

// Spec 6.10 step 9: the namespace is the longest list entry n for which the
// key without the prefix starts with "n-"; a key without one is other.
func TestSplitNamespace(t *testing.T) {
	ns, err := Namespaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"datasource-go", "datasource-go-proxy", "datasource-npm:cache-provider", "github-tags-datasource-v2", "datasource-docker-tags"} {
		if !slices.Contains(ns, want) {
			t.Fatalf("the extract has no namespace %s", want)
		}
	}
	tests := []struct{ key, want string }{
		{"plb:coderpunch:datasource-docker-tags-cache-decorator:https://ghcr.io:coderpunch/foo", "datasource-docker-tags"},
		{"plb:coderpunch:github-tags-datasource-v2-https://api.github.com/:actions:checkout", "github-tags-datasource-v2"},
		{"plb:coderpunch:datasource-npm:cache-provider-https://registry.npmjs.org/react", "datasource-npm:cache-provider"},
		{"plb:coderpunch:datasource-go-proxy-github.com/x/y", "datasource-go-proxy"},
		{"plb:coderpunch:datasource-go-github.com/x/y", "datasource-go"},
		{"plb:coderpunch:datasource-gox-1", OtherNamespace},
		{"plb:coderpunch:unknown-1", OtherNamespace},
		{"plb:other:preset-x", OtherNamespace},
	}
	for _, tt := range tests {
		if got := SplitNamespace(tt.key, "coderpunch", ns); got != tt.want {
			t.Errorf("SplitNamespace(%q) = %q, want %q", tt.key, got, tt.want)
		}
	}
}

// Spec 6.10 step 9: the cut of a key name in namesScript leaves the longest
// domain prefix and each namespace with its '-'.
func TestNameBytes(t *testing.T) {
	ns, err := Namespaces()
	if err != nil {
		t.Fatal(err)
	}
	domain := strings.Repeat("d", 32) + ".cs0123456789ab"
	if !jobconfig.ValidDomainID(domain) {
		t.Fatal("the longest domain ID is not valid")
	}
	if n := len(KeyPrefix(domain) + ns[0] + "-"); n > nameBytes {
		t.Errorf("a prefix with the namespace %s has %d bytes, more than %d", ns[0], n, nameBytes)
	}
}

// Spec 6.10 step 9 (M2 Q-12): plumbline depot kv-keys only reads the key
// names and prints one JSON object with the count of each namespace.
func TestRunKVKeys(t *testing.T) {
	f := NewFake()
	f.AddKeys("plb:d:preset-a", "plb:d:preset-b", "plb:d:datasource-go-proxy-x", "plb:d:zzz", "plb:e:preset-c")
	orig := kvKeysAdmin
	t.Cleanup(func() { kvKeysAdmin = orig })
	closed := false
	kvKeysAdmin = func(func(string) string) (Admin, func(), error) { return f, func() { closed = true }, nil }
	var out, errOut bytes.Buffer
	if code := RunKVKeys(context.Background(), []string{"--domain", "d"}, nil, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var got KeyCount
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := KeyCount{Domain: "d", Total: 4, Namespaces: map[string]int64{"preset": 2, "datasource-go-proxy": 1, OtherNamespace: 1}}
	if got.Domain != want.Domain || got.Total != want.Total || len(got.Namespaces) != 3 ||
		got.Namespaces["preset"] != 2 || got.Namespaces["datasource-go-proxy"] != 1 || got.Namespaces[OtherNamespace] != 1 {
		t.Errorf("output %+v, want %+v", got, want)
	}
	if !closed {
		t.Error("the connection is not closed")
	}
	for _, c := range f.Calls() {
		if c != "NAMES plb:d:* 1000" {
			t.Errorf("call %q: kv-keys only reads the key names", c)
		}
	}
	for _, args := range [][]string{nil, {"--domain"}, {"--domain", "d", "x"}, {"--other"}} {
		if code := RunKVKeys(context.Background(), args, nil, &out, &errOut); code != 2 {
			t.Errorf("args %v: exit %d, want 2", args, code)
		}
	}
	if code := RunKVKeys(context.Background(), []string{"--domain", "a*"}, nil, &out, &errOut); code != 1 {
		t.Errorf("bad domain: exit %d, want 1", code)
	}
	kvKeysAdmin = func(func(string) string) (Admin, func(), error) { return nil, nil, errors.New("no config") }
	if code := RunKVKeys(context.Background(), []string{"--domain", "d"}, nil, &out, &errOut); code != 1 {
		t.Errorf("config error: exit %d, want 1", code)
	}
}

// dupScan is an Admin whose SCAN pages return some keys again, as Valkey
// SCAN may ("A given element may be returned multiple times"), for example
// while the dict rehashes.
type dupScan struct {
	Admin
	pages [][]string
}

func (d *dupScan) NamesPage(_ context.Context, cursor uint64, _ string, _ int) (uint64, []Name, error) {
	next := cursor + 1
	if int(next) == len(d.pages) {
		next = 0
	}
	var out []Name
	for _, n := range d.pages[cursor] {
		h := fnv.New64a()
		_, _ = h.Write([]byte(n))
		out = append(out, Name{Start: n, Hash: h.Sum64()})
	}
	return next, out, nil
}

// Spec 6.10 step 9 (MT-08): kv-keys prints the count of each namespace. A
// key that SCAN returns in two pages counts once.
func TestCountNamespacesDeduplicates(t *testing.T) {
	d := &dupScan{Admin: NewFake(), pages: [][]string{
		{"plb:d:preset-a", "plb:d:zzz"},
		{"plb:d:preset-a", "plb:d:datasource-go-proxy-x"},
		{"plb:d:zzz", "plb:d:preset-b", "plb:d:preset-a"},
	}}
	got, err := CountNamespaces(context.Background(), d, "d")
	if err != nil {
		t.Fatal(err)
	}
	if got.Total != 4 || len(got.Namespaces) != 3 || got.Namespaces["preset"] != 2 ||
		got.Namespaces["datasource-go-proxy"] != 1 || got.Namespaces[OtherNamespace] != 1 {
		t.Errorf("count %+v, want total 4, preset 2, datasource-go-proxy 1, other 1", got)
	}
}

// manyKeys is an Admin with n keys, of which one in 100 has the namespace
// preset. It returns every tenth name two times.
// heap is the most live memory of the process during the count, and scans is
// the number of the times that the count starts at the first key.
type manyKeys struct {
	Admin
	n     int
	heap  int64
	scans int
}

func (m *manyKeys) NamesPage(_ context.Context, cursor uint64, _ string, batch int) (uint64, []Name, error) {
	if cursor == 0 {
		m.scans++
	}
	out := make([]Name, 0, batch+1)
	i := int(cursor)
	for ; i < m.n && len(out) < batch; i++ {
		n := Name{Hash: uint64(i) * 0x9e3779b97f4a7c15}
		if i%100 == 0 {
			n.Start = "plb:d:preset-x"
		}
		out = append(out, n)
		if i%10 == 0 {
			out = append(out, n)
		}
	}
	if i%50_000 < batch {
		m.heap = max(m.heap, liveHeap())
	}
	if i >= m.n {
		return 0, out, nil
	}
	return uint64(i), out, nil
}

func liveHeap() int64 {
	runtime.GC()
	runtime.GC()
	var s runtime.MemStats
	runtime.ReadMemStats(&s)
	return int64(s.HeapAlloc)
}

// Spec 6.10 step 9: kv-keys keeps at most 2,000,000 hashes of names at a time,
// 16 MB. It reads the names of 1,000,000 keys one time. It counts more keys
// than it can keep exactly, in more passes.
func TestCountNamespacesMemory(t *testing.T) {
	for n, scans := range map[int]int{1_000_000: 1, 2_400_000: 3} {
		base := liveHeap()
		m := &manyKeys{n: n}
		got, err := CountNamespaces(context.Background(), m, "d")
		if err != nil || got.Total != int64(n) || got.Namespaces["preset"] != int64(n)/100 || got.Namespaces[OtherNamespace] != int64(n)*99/100 {
			t.Errorf("%d keys: count %+v, %v", n, got, err)
		}
		if m.scans != scans {
			t.Errorf("%d keys: %d scans of all names, want %d", n, m.scans, scans)
		}
		t.Logf("%d keys: %.1f MiB", n, float64(m.heap-base)/(1<<20))
		if used := m.heap - base; used > 17<<20 {
			t.Errorf("%d keys hold %d bytes, want at most 17 MiB", n, used)
		}
	}
}
