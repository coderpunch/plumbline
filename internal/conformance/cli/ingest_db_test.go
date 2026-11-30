package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/ingest"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
)

// CT-07, FR-RPT-001, Spec 5.4.6 check 2 ("the report shape and the
// Repository finished line still pass the ingest tests"), Spec 7.6 steps 1
// to 4: the ingest of internal/ingest, as the role plumbline_api, reads the
// recorded report and debug log of the pinned CLI and writes the job_result
// columns that the recorded lines give. It needs the database of the
// environment pg; the other CT-07 tests need none.
func TestCT07IngestReadsRecordings(t *testing.T) {
	_, dir := currentPin(t)
	ctx := context.Background()
	for i, rec := range recordings(t, dir) {
		t.Run(rec.name, func(t *testing.T) {
			env := logstoretest.New(t) // one scratch database for each recording: one repository row
			stores, err := logstore.NewStores(config.LogStore{}, env.API)
			if err != nil {
				t.Fatal(err)
			}
			arts := logstore.NewArtifacts(stores, 30, nil)
			g := ingest.New(ingest.Options{DB: env.API, Logs: logstore.NewReader(env.API, stores, 30),
				Log: slog.New(slog.DiscardHandler)})
			j := env.ActiveJob(t, fixtureRepo)
			for _, up := range []struct {
				kind string
				body []byte
			}{{logstore.KindReport, rec.report}, {logstore.KindDebugLog, rec.log}} {
				if _, err := arts.Put(ctx, env.API, logstore.PutRequest{JobID: j.ID, Attempt: j.Attempt, RepoID: j.RepoID,
					Kind: up.kind, LogKey: j.LogKey, Body: bytes.NewReader(up.body), Max: 16 << 20}); err != nil {
					t.Fatal(err)
				}
			}
			if err := g.Run(ctx, j.ID); err != nil {
				t.Fatalf("ingest: %v", err)
			}
			var (
				status, result *string
				duration       *int64
				present        bool
				httpReq        []byte
				content        *int64
			)
			if err := env.Admin.QueryRow(ctx, `SELECT cli_status, cli_result, duration_ms, report_present, http_requests, content_created
  FROM plumbline.job_result WHERE job_id = $1 AND attempt = $2`, j.ID, j.Attempt).
				Scan(&status, &result, &duration, &present, &httpReq, &content); err != nil {
				t.Fatal(err)
			}

			fin := logLines(t, rec.log, "Repository finished")[0]
			wantDur, _ := fin["durationMs"].(json.Number).Int64()
			if duration == nil || *duration != wantDur {
				t.Errorf("duration_ms %v, the line has %d", duration, wantDur)
			}
			if !present {
				t.Error("report_present is false: the ingest did not find the entry of the repository")
			}
			wantResult, _ := fin["result"].(string)
			if got := deref(result); got != wantResult {
				t.Errorf("cli_result %q, the line has %q", got, wantResult)
			}
			wantStatus, _ := fin["status"].(string)
			if wantStatus == "" {
				// Spec 7.6: the report status when the line has none.
				v, _ := ingest.Decode(rec.report)
				repos, _ := v.(ingest.Object).Object("repositories")
				entry, _ := repos[0].Value.(ingest.Object)
				wantStatus, _ = entry.String("status")
			}
			if got := deref(status); got != wantStatus {
				t.Errorf("cli_status %q, want %q", got, wantStatus)
			}
			if content == nil || *content != 0 {
				t.Errorf("content_created %v, want 0 for a dry run", content)
			}
			var hosts map[string]int64
			if err := json.Unmarshal(httpReq, &hosts); err != nil {
				t.Fatal(err)
			}
			want := map[string]int64{}
			for _, st := range logLines(t, rec.log, "HTTP statistics") {
				hs, _ := st["hosts"].(map[string]any)
				for h, v := range hs {
					n, _ := v.(map[string]any)["count"].(json.Number).Int64()
					want[h] = n
				}
			}
			if len(hosts) != len(want) {
				t.Errorf("http_requests %v, the line has %v", hosts, want)
			}
			for h, n := range want {
				if hosts[h] != n {
					t.Errorf("http_requests[%s] = %d, the line has %d", h, hosts[h], n)
				}
			}
			if i == 0 && len(want) == 0 {
				t.Error("dry-run-full: the recording has no HTTP statistics")
			}
		})
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
