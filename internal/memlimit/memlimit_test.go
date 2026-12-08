package memlimit

import (
	"errors"
	"math"
	"os"
	"runtime/debug"
	"testing"
)

func files(m map[string]string) func(string) ([]byte, error) {
	return func(name string) ([]byte, error) {
		if v, ok := m[name]; ok {
			return []byte(v), nil
		}
		return nil, os.ErrNotExist
	}
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// TestLimit checks the soft memory limit of Spec 10.2.3: 90 % of the
// cgroup v2 limit, else of the cgroup v1 limit; nothing when GOMEMLIMIT is
// set, when the container has no limit, or when no file gives one.
func TestLimit(t *testing.T) {
	const gib = 1 << 30
	for _, c := range []struct {
		name             string
		env, files       map[string]string
		limit, container int64
	}{
		{"v2", nil, map[string]string{CgroupV2File: "1073741824\n"}, gib * 9 / 10, gib},
		{"v2 before v1", nil, map[string]string{CgroupV2File: "2147483648\n", CgroupV1File: "1073741824\n"}, 2 * gib * 9 / 10, 2 * gib},
		{"v2 max", nil, map[string]string{CgroupV2File: "max\n", CgroupV1File: "1073741824\n"}, 0, 0},
		{"v1", nil, map[string]string{CgroupV1File: "536870912\n"}, 512 << 20 * 9 / 10, 512 << 20},
		{"v1 unlimited", nil, map[string]string{CgroupV1File: "9223372036854771712\n"}, 0, 0},
		{"GOMEMLIMIT", map[string]string{"GOMEMLIMIT": "700MiB"}, map[string]string{CgroupV2File: "1073741824"}, 0, 0},
		{"no file", nil, nil, 0, 0},
		{"bad value", nil, map[string]string{CgroupV2File: "lots"}, 0, 0},
		{"zero", nil, map[string]string{CgroupV2File: "0"}, 0, 0},
	} {
		limit, container := Limit(env(c.env), files(c.files))
		if limit != c.limit || container != c.container {
			t.Errorf("%s: limit %d of %d, want %d of %d", c.name, limit, container, c.limit, c.container)
		}
	}
}

// TestSet checks that Set gives the limit to the runtime, and leaves the
// runtime limit as it is when it has none.
func TestSet(t *testing.T) {
	old := debug.SetMemoryLimit(-1)
	defer debug.SetMemoryLimit(old)

	debug.SetMemoryLimit(math.MaxInt64)
	limit, _ := Set(env(nil), files(map[string]string{CgroupV2File: "1073741824"}))
	if got := debug.SetMemoryLimit(-1); limit != 1<<30*9/10 || got != limit {
		t.Errorf("Set gave %d, the runtime has %d", limit, got)
	}
	debug.SetMemoryLimit(math.MaxInt64)
	if limit, _ := Set(env(nil), func(string) ([]byte, error) { return nil, errors.New("no cgroup") }); limit != 0 {
		t.Errorf("Set without a cgroup gave %d", limit)
	}
	if got := debug.SetMemoryLimit(-1); got != math.MaxInt64 {
		t.Errorf("the runtime limit changed to %d", got)
	}
}
