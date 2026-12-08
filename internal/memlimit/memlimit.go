// Package memlimit sets the soft memory limit of the Go runtime from the
// memory limit of the container (Spec 10.2.3). Without it, the garbage
// collector of a process with a large heap works by GOGC only, and the
// heap can grow to two times its live part: the kernel then stops the
// container at its limit before the collector works.
package memlimit

import (
	"math"
	"runtime/debug"
	"strconv"
	"strings"
)

// Percent is the part of the container memory limit that the soft limit
// gives the Go heap; the rest is for the stacks, the buffers outside the
// heap and the runtime.
//
// Design choice: 90 %, the value that common Go tools use.
const Percent = 90

// The memory limit files of cgroup v2 and of cgroup v1.
const (
	CgroupV2File = "/sys/fs/cgroup/memory.max"
	CgroupV1File = "/sys/fs/cgroup/memory/memory.limit_in_bytes"
)

// unlimitedV1 is the lowest value of cgroup v1 that means "no limit"
// (the kernel gives the largest page multiple below 2^63).
const unlimitedV1 = 1 << 62

// Limit returns the soft memory limit for the process: Percent of the
// container memory limit, and that container limit. It returns 0 when the
// variable GOMEMLIMIT is set (the runtime already uses it) or when no
// cgroup file gives a limit.
func Limit(getenv func(string) string, readFile func(string) ([]byte, error)) (limit, container int64) {
	if getenv("GOMEMLIMIT") != "" {
		return 0, 0
	}
	for _, f := range []string{CgroupV2File, CgroupV1File} {
		b, err := readFile(f)
		if err != nil {
			continue
		}
		s := strings.TrimSpace(string(b))
		if s == "max" {
			return 0, 0
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n <= 0 || n >= unlimitedV1 {
			return 0, 0
		}
		return int64(float64(n) * Percent / 100), n
	}
	return 0, 0
}

// Set sets the soft memory limit of Limit with debug.SetMemoryLimit and
// returns it; 0 means that it set nothing.
func Set(getenv func(string) string, readFile func(string) ([]byte, error)) (limit, container int64) {
	limit, container = Limit(getenv, readFile)
	if limit > 0 && limit < math.MaxInt64 {
		debug.SetMemoryLimit(limit)
	}
	return limit, container
}
