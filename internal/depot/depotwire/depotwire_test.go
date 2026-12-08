package depotwire

import (
	"encoding/json"
	"testing"
)

// TestStatsShape: the JSON form of the stats answer is the shape of
// Spec 6.6 ("Admin API and deletion") and of DepotStats in Spec 7.4.
func TestStatsShape(t *testing.T) {
	s := Stats{
		Hosts: map[string]Counts{"nodejs.org": {Entries: 1, Bytes: 2, Hit: 3, Miss: 4, Error: 5}},
		Total: Counts{Entries: 1, Bytes: 2, Hit: 3, Miss: 4, Error: 5},
	}
	got, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"hosts":{"nodejs.org":{"entries":1,"bytes":2,"hit":3,"miss":4,"error":5}},"total":{"entries":1,"bytes":2,"hit":3,"miss":4,"error":5}}`
	if string(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// TestReplicaResultShape: Spec 7.4 replicas[] null rules: stats absent if
// the replica did not answer; deleted only for a purge; error absent if the
// replica answered (the example body of the 502 depot-partial answer).
func TestReplicaResultShape(t *testing.T) {
	three := int64(3)
	cases := []struct {
		in   ReplicaResult
		want string
	}{
		{ReplicaResult{Replica: "depot-http-0", Deleted: &three}, `{"replica":"depot-http-0","deleted":3}`},
		{ReplicaResult{Replica: "depot-http-1", Error: ErrTimeout}, `{"replica":"depot-http-1","error":"timeout"}`},
		{ReplicaResult{Replica: "depot-http-0", Stats: &Stats{Hosts: map[string]Counts{}}},
			`{"replica":"depot-http-0","stats":{"hosts":{},"total":{"entries":0,"bytes":0,"hit":0,"miss":0,"error":0}}}`},
	}
	for _, c := range cases {
		got, err := json.Marshal(c.in)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != c.want {
			t.Errorf("got %s, want %s", got, c.want)
		}
	}
}

// TestPurgeShapes: the purge bodies of Spec 6.6 and the 200 answer
// {"deleted": n} (Spec 7.4).
func TestPurgeShapes(t *testing.T) {
	for _, c := range []struct {
		in   any
		want string
	}{
		{PurgeRequest{URL: "https://nodejs.org/dist/index.json"}, `{"url":"https://nodejs.org/dist/index.json"}`},
		{PurgeRequest{Host: "nodejs.org"}, `{"host":"nodejs.org"}`},
		{PurgeResponse{Deleted: 7}, `{"deleted":7}`},
	} {
		got, err := json.Marshal(c.in)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != c.want {
			t.Errorf("got %s, want %s", got, c.want)
		}
	}
}

// TestStatusErrorAndAdd: "status-<code>" of Spec 7.4 and the sum of counts
// (Spec 7.4 total: the sum over the replicas).
func TestStatusErrorAndAdd(t *testing.T) {
	if got := StatusError(401); got != "status-401" {
		t.Errorf("StatusError(401) = %q", got)
	}
	c := Counts{Entries: 1, Bytes: 10, Hit: 2, Miss: 3, Error: 4}
	c.Add(Counts{Entries: 1, Bytes: 5, Hit: 1, Miss: 1, Error: 1})
	if c != (Counts{Entries: 2, Bytes: 15, Hit: 3, Miss: 4, Error: 5}) {
		t.Errorf("Add = %+v", c)
	}
}
