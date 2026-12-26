package logstoretest

import (
	"bytes"
	"os"
	"os/exec"
	"runtime"
	"runtime/metrics"
	"strings"
	"sync/atomic"
	"testing"
)

// ExactHeap prepares a test that measures the heap. It runs the test in a
// process of its own, where each collection stops the world: a concurrent
// collection also counts what the program allocates while it runs. In that
// process it returns true. In the process of go test it takes over the
// result and returns false, and the test returns.
func ExactHeap(t *testing.T) bool {
	t.Helper()
	const mode = "gcstoptheworld=1"
	if strings.Contains(os.Getenv("GODEBUG"), mode) {
		return true
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v", "-test.timeout=5m")
	cmd.Env = append(os.Environ(), "GODEBUG="+mode)
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	switch {
	case bytes.Contains(out, []byte("--- SKIP: "+t.Name())):
		t.SkipNow()
	case err != nil, !bytes.Contains(out, []byte("--- PASS: "+t.Name())):
		t.Fatalf("the test in its own process: %v", err)
	}
	return false
}

// LiveHeap collects the heap and returns the bytes of the live objects of
// the process. The second collection also frees what is in a sync.Pool.
func LiveHeap() int64 {
	runtime.GC()
	runtime.GC()
	return LastHeap()
}

// LastHeap returns the bytes that the last collection found live. The first
// metric can count an object two times, when two workers mark it at the same
// time. The second one also has what the program allocated after the
// collection. So the smaller value is the better one.
func LastHeap() int64 {
	s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}, {Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(s)
	return int64(min(s[0].Value.Uint64(), s[1].Value.Uint64()))
}

// PeakHeap runs f and returns the largest live heap that it sees while f
// runs, above the live heap before f. It collects the heap again and again,
// so it sees each buffer that lives for some milliseconds.
func PeakHeap(f func()) int64 {
	base := LiveHeap()
	var stop atomic.Bool
	peak := make(chan int64)
	go func() {
		var top int64
		for !stop.Load() {
			runtime.GC()
			top = max(top, LastHeap())
		}
		peak <- top
	}()
	f()
	stop.Store(true)
	return <-peak - base
}
