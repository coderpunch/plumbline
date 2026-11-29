package dispatch

import (
	"slices"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
)

// TestPoolFilter: the queue list of a pool, or the flag all (Spec 4.8.5,
// Spec 4.9.5).
func TestPoolFilter(t *testing.T) {
	cases := []struct {
		queues []string
		want   []string
		all    bool
	}{
		{[]string{"main"}, []string{"main"}, false},
		{[]string{"canary", "dryrun", "canary"}, []string{"canary", "dryrun"}, false},
		{[]string{"all"}, nil, true},
		{[]string{"main", "all"}, []string{"main"}, true},
	}
	for _, tc := range cases {
		f := poolFilter(config.Pool{Name: "p", Queues: tc.queues})
		if f.Pool != "p" || f.AllQueues != tc.all || !slices.Equal(f.Queues, tc.want) {
			t.Errorf("%v: %+v", tc.queues, f)
		}
	}
}

// TestQueueWarnings: the start warnings of Spec 4.8.5 (overlapping pools)
// and Spec 4.8.6 (a declared queue or an assignment without a pool, EE-057).
func TestQueueWarnings(t *testing.T) {
	c := testConfig()
	c.Queues = []config.Queue{{Name: "canary"}, {Name: "large"}}
	c.Assignments = config.Assignments{Repos: map[string]string{"Org1/Big": "large", "org1/x": "canary"}}
	c.Pools = append(c.Pools, config.Pool{Name: "canary", Queues: []string{"canary"}})
	w := QueueWarnings(c)
	joined := strings.Join(w, "\n")
	if len(w) != 2 || !strings.Contains(joined, `declared queue "large"`) || !strings.Contains(joined, `"org1/big" names queue "large"`) {
		t.Errorf("warnings = %q", w)
	}
	c.Pools = append(c.Pools, config.Pool{Name: "rest", Queues: []string{"all"}})
	w = QueueWarnings(c)
	if len(w) != 1 || !strings.Contains(w[0], `pool "rest" lists all`) {
		t.Errorf("warnings with an all pool = %q", w)
	}
}

// TestClassesInUse: the classes of the pools, each once.
func TestClassesInUse(t *testing.T) {
	got := classesInUse([]config.Pool{{Class: "m"}, {Class: "s"}, {Class: "m"}})
	if !slices.Equal(got, []string{"m", "s"}) {
		t.Errorf("classesInUse = %v", got)
	}
}
