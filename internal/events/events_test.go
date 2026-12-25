package events

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
)

func ptr[T any](v T) *T { return &v }

// UT-15 (types part), Spec 7.9 "Typed event schema" and the field rules
// (Design choice: M5 Q-43): the golden envelope JSON of each of the nine
// types. Unknown values are present as null; times are RFC 3339 UTC with
// milliseconds and Z; org, repository and jobId are absent without a value.
func TestGoldenEnvelopes(t *testing.T) {
	at := time.Date(2026, 11, 28, 11, 21, 44, 310_999_000, time.FixedZone("CET", 3600))
	merged := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	job := "fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb"
	tests := []struct {
		typ, org, repo, job string
		data                any
		want                string
	}{
		{TypeJobQueued, "coderpunch", "coderpunch/h3xinfra", job,
			JobQueued{Reason: "schedule-cold", Priority: 10, Change: ChangeInserted},
			`{"id":"981","type":"job.queued","schemaVersion":1,"time":"2026-11-28T10:21:44.310Z","org":"coderpunch","repository":"coderpunch/h3xinfra","jobId":"` + job + `","data":{"reason":"schedule-cold","priority":10,"change":"inserted","queueName":null,"notBefore":null}}`},
		{TypeJobQueued, "coderpunch", "coderpunch/h3xinfra", job,
			JobQueued{Reason: "api-request", Priority: 40, Change: ChangeUpdated, QueueName: ptr("big"), NotBefore: TimestampOf(merged)},
			`{"id":"981","type":"job.queued","schemaVersion":1,"time":"2026-11-28T10:21:44.310Z","org":"coderpunch","repository":"coderpunch/h3xinfra","jobId":"` + job + `","data":{"reason":"api-request","priority":40,"change":"updated","queueName":"big","notBefore":"2026-11-28T10:00:00.000Z"}}`},
		{TypeJobStarted, "coderpunch", "coderpunch/h3xinfra", job,
			JobStarted{Pool: "default", Class: "small", Attempt: 1},
			`{"id":"981","type":"job.started","schemaVersion":1,"time":"2026-11-28T10:21:44.310Z","org":"coderpunch","repository":"coderpunch/h3xinfra","jobId":"` + job + `","data":{"pool":"default","class":"small","node":null,"attempt":1,"queueName":null}}`},
		{TypeJobFinished, "coderpunch", "coderpunch/h3xinfra", job,
			JobFinished{Status: "success", PlumblineOutcome: "success", Reason: "schedule-cold", DurationMs: ptr[int64](192034), RepositoryStatus: "activated"},
			`{"id":"981","type":"job.finished","schemaVersion":1,"time":"2026-11-28T10:21:44.310Z","org":"coderpunch","repository":"coderpunch/h3xinfra","jobId":"` + job + `","data":{"status":"success","plumblineOutcome":"success","reason":"schedule-cold","durationMs":192034,"repositoryStatus":"activated"}}`},
		{TypeJobFinished, "coderpunch", "coderpunch/h3xinfra", job,
			JobFinished{Status: "cancelled", PlumblineOutcome: "cancelled", Reason: "api-request", RepositoryStatus: "activated"},
			`{"id":"981","type":"job.finished","schemaVersion":1,"time":"2026-11-28T10:21:44.310Z","org":"coderpunch","repository":"coderpunch/h3xinfra","jobId":"` + job + `","data":{"status":"cancelled","plumblineOutcome":"cancelled","reason":"api-request","durationMs":null,"repositoryStatus":"activated"}}`},
		{TypeRepoStatusChanged, "coderpunch", "coderpunch/h3xinfra", job,
			RepoStatusChanged{From: "onboarding", To: "activated"},
			`{"id":"981","type":"repo.status_changed","schemaVersion":1,"time":"2026-11-28T10:21:44.310Z","org":"coderpunch","repository":"coderpunch/h3xinfra","jobId":"` + job + `","data":{"from":"onboarding","to":"activated"}}`},
		{TypePRCreated, "coderpunch", "coderpunch/h3xinfra", "",
			PRCreated{PRNumber: 12, PRTitle: "Update <lodash> & co", BranchName: "renovate/lodash", Link: "https://github.com/coderpunch/h3xinfra/pull/12"},
			`{"id":"981","type":"pr.created","schemaVersion":1,"time":"2026-11-28T10:21:44.310Z","org":"coderpunch","repository":"coderpunch/h3xinfra","data":{"prNumber":12,"prTitle":"Update \u003clodash\u003e \u0026 co","branchName":"renovate/lodash","link":"https://github.com/coderpunch/h3xinfra/pull/12"}}`},
		{TypePRMerged, "coderpunch", "coderpunch/h3xinfra", job,
			PRMerged{PRNumber: 12, BranchName: "renovate/lodash", Link: "https://github.com/coderpunch/h3xinfra/pull/12", MergedAt: Timestamp(merged)},
			`{"id":"981","type":"pr.merged","schemaVersion":1,"time":"2026-11-28T10:21:44.310Z","org":"coderpunch","repository":"coderpunch/h3xinfra","jobId":"` + job + `","data":{"prNumber":12,"branchName":"renovate/lodash","link":"https://github.com/coderpunch/h3xinfra/pull/12","mergedAt":"2026-11-28T10:00:00.000Z"}}`},
		{TypeQueueChanged, "", "", "",
			QueueChanged{Queue: "big", Action: QueueCreated},
			`{"id":"981","type":"queue.changed","schemaVersion":1,"time":"2026-11-28T10:21:44.310Z","data":{"queue":"big","action":"created","target":null}}`},
		{TypeQueueChanged, "coderpunch", "coderpunch/h3xinfra", "",
			QueueChanged{Queue: "big", Action: QueueAssigned, Target: ptr("coderpunch/h3xinfra")},
			`{"id":"981","type":"queue.changed","schemaVersion":1,"time":"2026-11-28T10:21:44.310Z","org":"coderpunch","repository":"coderpunch/h3xinfra","data":{"queue":"big","action":"assigned","target":"coderpunch/h3xinfra"}}`},
		{TypeOrgInstalled, "coderpunch", "", "",
			OrgInstallation{InstallationID: 42, RepositorySelection: ptr("all")},
			`{"id":"981","type":"org.installed","schemaVersion":1,"time":"2026-11-28T10:21:44.310Z","org":"coderpunch","data":{"installationId":42,"repositorySelection":"all"}}`},
		{TypeOrgUninstalled, "coderpunch", "", "",
			OrgInstallation{InstallationID: 42, RepositorySelection: ptr("selected")},
			`{"id":"981","type":"org.uninstalled","schemaVersion":1,"time":"2026-11-28T10:21:44.310Z","org":"coderpunch","data":{"installationId":42,"repositorySelection":"selected"}}`},
		// A NULL org.repository_selection is null, not "".
		{TypeOrgInstalled, "coderpunch", "", "",
			OrgInstallation{InstallationID: 42},
			`{"id":"981","type":"org.installed","schemaVersion":1,"time":"2026-11-28T10:21:44.310Z","org":"coderpunch","data":{"installationId":42,"repositorySelection":null}}`},
	}
	seen := map[string]bool{}
	for _, tc := range tests {
		seen[tc.typ] = true
		data, err := encodeData(tc.data)
		if err != nil {
			t.Fatal(err)
		}
		payload, _ := json.Marshal(map[string]any{"data": json.RawMessage(data)})
		if tc.org != "" {
			payload, _ = json.Marshal(map[string]any{"org": tc.org, "repository": tc.repo, "jobId": tc.job, "data": json.RawMessage(data)})
		}
		e, err := FromRow(981, tc.typ, SchemaVersion, "k", payload, at)
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.typ, got, tc.want)
		}
	}
	for _, typ := range Types {
		if !seen[typ] {
			t.Errorf("no golden envelope for %s", typ)
		}
	}
	if len(Types) != 9 {
		t.Errorf("%d types, Spec 7.9 has nine", len(Types))
	}
}

// Spec 7.9 example envelope, byte for byte (time with milliseconds, Z).
func TestSpecExampleEnvelope(t *testing.T) {
	e := TypedEvent{ID: "981", Type: TypeJobFinished, SchemaVersion: 1,
		Time: time.Date(2026, 11, 28, 10, 21, 44, 310_000_000, time.UTC), Org: "coderpunch",
		Repository: "coderpunch/h3xinfra", JobID: "fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb",
		Data: json.RawMessage(`{"status":"success","plumblineOutcome":"success","reason":"schedule-cold","durationMs":192034,"repositoryStatus":"activated"}`),
		Key:  "coderpunch/h3xinfra"}
	got, _ := json.Marshal(e)
	want := `{"id":"981","type":"job.finished","schemaVersion":1,"time":"2026-11-28T10:21:44.310Z","org":"coderpunch","repository":"coderpunch/h3xinfra","jobId":"fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb","data":{"status":"success","plumblineOutcome":"success","reason":"schedule-cold","durationMs":192034,"repositoryStatus":"activated"}}`
	if string(got) != want {
		t.Fatalf("got %s", got)
	}
	if got, _ := json.Marshal(TypedEvent{ID: "1"}); string(got) != `{"id":"1","type":"","schemaVersion":0,"time":"0001-01-01T00:00:00.000Z","data":null}` {
		t.Fatalf("empty data: %s", got)
	}
}

// Spec 10.4: the stream and sink values are the label values of package
// metrics.
func TestConstantsMatchMetrics(t *testing.T) {
	for a, b := range map[string]string{StreamRaw: metrics.StreamRaw, StreamTyped: metrics.StreamTyped,
		SinkLog: metrics.SinkLog, SinkHTTP: metrics.SinkHTTP, SinkKafka: metrics.SinkKafka} {
		if a != b {
			t.Errorf("events %q != metrics %q", a, b)
		}
	}
}

// Spec 7.9 "Writers of the outbox" and "Streams": the sinks of a new row
// and the raw stream switch.
func TestTypedSinksAndRawStream(t *testing.T) {
	tests := []struct {
		c     config.Events
		sinks []string
		raw   bool
	}{
		{config.Events{Typed: true, RawStream: true}, nil, false},
		{config.Events{Sinks: []string{"log"}, Typed: true, RawStream: true}, []string{"log"}, false},
		{config.Events{Sinks: []string{"kafka", "http", "log"}, Typed: true, RawStream: true}, []string{"kafka", "http", "log"}, true},
		{config.Events{Sinks: []string{"kafka", "kafka"}, Typed: true}, []string{"kafka"}, false},
		{config.Events{Sinks: []string{"kafka", "log"}, Typed: false, RawStream: true}, nil, true},
		{config.Events{Sinks: []string{"http"}, Typed: false, RawStream: true}, nil, false},
	}
	for _, tc := range tests {
		if got := TypedSinks(tc.c); !slices.Equal(got, tc.sinks) {
			t.Errorf("%+v: TypedSinks %v, want %v", tc.c, got, tc.sinks)
		}
		if got := RawStreamOn(tc.c); got != tc.raw {
			t.Errorf("%+v: RawStreamOn %v, want %v", tc.c, got, tc.raw)
		}
		o := NewOutbox(tc.c)
		if (o != nil) != (len(tc.sinks) > 0) || o.Enabled() != (len(tc.sinks) > 0) || !slices.Equal(o.Sinks(), tc.sinks) {
			t.Errorf("%+v: NewOutbox %v", tc.c, o)
		}
	}
	// A nil *Outbox writes nothing and needs no database.
	var o *Outbox
	if err := o.WriteForRepo(t.Context(), nil, TypeJobQueued, 1, nil, JobQueued{}); err != nil {
		t.Fatal(err)
	}
	if err := o.WriteForOrg(t.Context(), nil, TypeOrgInstalled, 1, OrgInstallation{}); err != nil {
		t.Fatal(err)
	}
	if err := o.WriteKeyed(t.Context(), nil, TypeQueueChanged, "q", QueueChanged{}); err != nil {
		t.Fatal(err)
	}
}

// Design choice (encodeData): an escaped U+0000 becomes U+FFFD, so jsonb
// takes the data; an escaped backslash before u0000 stays.
func TestEncodeDataNUL(t *testing.T) {
	got, err := encodeData(PRCreated{PRTitle: "a\x00b", BranchName: `c\u0000`})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"prNumber":0,"prTitle":"a\ufffdb","branchName":"c\\u0000","link":""}`
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	if _, err := encodeData(json.RawMessage("{")); err == nil {
		t.Fatal("invalid JSON passed")
	}
	if _, err := encodeData(func() {}); err == nil {
		t.Fatal("a func passed")
	}
}

// FromRow refuses a payload that does not decode.
func TestFromRowBadPayload(t *testing.T) {
	if _, err := FromRow(1, TypeJobQueued, 1, "k", []byte("x"), time.Now()); err == nil {
		t.Fatal("bad payload passed")
	}
}
