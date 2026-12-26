package server

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/memlimit"
	"github.com/coderpunch/plumbline/internal/store"
)

// maxConnections is the initial value of database.maxConnections for each
// role (Spec 9.2; the config package tests it).
var maxConnections = map[config.Role]int{config.RoleController: 8, config.RoleAPI: 16, config.RoleWebhook: 4}

// s3SocketKiB is what the kernel can hold for the S3 connections of
// plumbline-api: 8 downloads of a log with a receive buffer of 1 MiB, and 50
// uploads with a send buffer of 256 KiB (Spec 3.5.4, 3.5.5; the test of the
// API role compares the two sizes with the connections). The kernel doubles
// the values.
const s3SocketKiB = 8*2*1024 + 50*2*256

// Spec 10.2.5 (ADR-040): the memory table of the roles.
//
//   - The row "Open connections" is the sum of the connection limits of Spec
//     7.1 times the measured memory of one connection.
//   - The sum of the parts of a role is right, and it stays 40 MiB below the
//     soft memory limit of the Go runtime for the memory limit of the chart.
//   - The socket buffers fit into the rest of the container.
func TestMemoryOfRoles(t *testing.T) {
	b, err := os.ReadFile("../../docs/specification/10-operations.md")
	if err != nil {
		t.Fatal(err)
	}
	_, sec, ok := strings.Cut(string(b), "\n### 10.2.5 ")
	if !ok {
		t.Fatal("no Section 10.2.5")
	}
	sec, _, _ = strings.Cut(sec, "\n## ")

	number := func(s string) int {
		t.Helper()
		n, err := strconv.Atoi(s)
		if err != nil {
			t.Fatalf("Section 10.2.5: %v", err)
		}
		return n
	}
	sum, open, parts := map[string]int{}, map[string]int{}, map[string]int{}
	totals := map[string][]string{}
	for _, line := range strings.Split(sec, "\n") {
		c := strings.Split(line, "|")
		for i := range c {
			c[i] = strings.TrimSpace(c[i])
		}
		if len(c) < 6 || !strings.HasPrefix(c[1], "`") {
			continue
		}
		role := strings.Trim(c[1], "`")
		switch len(c) {
		case 6: // role, part, bound, MiB
			n := number(c[4])
			sum[role] += n
			parts[role]++
			if c[2] == "Open connections" {
				open[role] = n
			}
		case 7: // role, sum, soft limit, socket buffers, limit
			totals[role] = c[2:6]
		}
	}

	for _, r := range []struct {
		role  config.Role
		name  string
		chart string // the component in the values of the chart
	}{
		{config.RoleAPI, "plumbline-api", "api"},
		{config.RoleController, "plumbline-controller", "controller"},
		{config.RoleWebhook, "plumbline-webhook", "webhook"},
		{config.RoleDepotHTTP, "depot-http", "depotHttp"},
	} {
		var heap, sockets int // KiB
		for _, l := range listenerLimits[r.role] {
			if l.Conns.With != "" {
				continue // counts with the other listener
			}
			n := l.Conns.Total + connReserve
			heap += n * int(connKiB[l.MaxHeaderBytes])
			sockets += n * 2 * (l.ReadBuffer + l.WriteBuffer) >> 10 // the kernel doubles the value
		}
		sockets += maxConnections[r.role] * 4 * store.SocketBuffer >> 10
		if r.role == config.RoleAPI {
			sockets += s3SocketKiB
		}
		mib := func(kib int) int { return (kib + 1023) >> 10 }
		if open[r.name] != mib(heap) {
			t.Errorf("%s: the row \"Open connections\" has %d MiB, the limits of the code give %d", r.name, open[r.name], mib(heap))
		}
		limit := chartMemoryMiB(t, r.chart)
		soft := limit * memlimit.Percent / 100
		want := []string{strconv.Itoa(sum[r.name]), strconv.Itoa(soft), strconv.Itoa(mib(sockets)), strconv.Itoa(limit)}
		if fmt.Sprint(totals[r.name]) != fmt.Sprint(want) {
			t.Errorf("%s: the table of the sums has %v, want %v (sum, soft limit, socket buffers, limit of the chart)", r.name, totals[r.name], want)
		}
		if parts[r.name] < 3 || sum[r.name] > soft-40 {
			t.Errorf("%s: %d parts with a sum of %d MiB, want a sum 40 MiB below the soft limit of %d MiB", r.name, parts[r.name], sum[r.name], soft)
		}
		if mib(sockets) > limit-soft {
			t.Errorf("%s: the socket buffers can take %d MiB, but only %d MiB are outside the soft limit", r.name, mib(sockets), limit-soft)
		}
	}
}

// chartMemoryMiB returns resources.limits.memory of a component in the
// default values of the chart.
func chartMemoryMiB(t *testing.T, component string) int {
	t.Helper()
	b, err := os.ReadFile("../../charts/plumbline/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]yaml.Node
	if err := yaml.Unmarshal(b, &values); err != nil {
		t.Fatal(err)
	}
	var c struct {
		Resources struct {
			Limits struct {
				Memory string `yaml:"memory"`
			} `yaml:"limits"`
		} `yaml:"resources"`
	}
	node := values[component]
	if err := node.Decode(&c); err != nil {
		t.Fatal(err)
	}
	n, ok := strings.CutSuffix(c.Resources.Limits.Memory, "Mi")
	mib, err := strconv.Atoi(n)
	if !ok || err != nil {
		t.Fatalf("%s.resources.limits.memory is %q, want a value in Mi", component, c.Resources.Limits.Memory)
	}
	return mib
}
