package ingest

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strings"

	"github.com/coderpunch/plumbline/internal/model"
)

// The messages of the CLI log lines that the ingest reads (Spec 7.6
// "Inputs", Spec 6.10).
const (
	msgFinished      = "Repository finished"
	msgHTTPStats     = "HTTP statistics"
	msgHTTPCache     = "HTTP cache statistics"
	msgDatasource    = "Datasource cache statistics"
	msgPRCreated     = "PR created"
	msgCommentAdded  = "Comment added"
	msgIssueCreated  = "Issue created"
	msgArtifactError = "artifactErrors"
	// The parsed repository configuration file (Spec 7.6 "Branch prefix";
	// renovate/lib/workers/repository/init/merge.ts:L156, L181-L184).
	msgRepoConfig    = "Repository config"
	msgPackageConfig = "package.json>renovate config"
)

// Limits of the ingest (Spec 7.6, Spec 6.10; initial).
const (
	MaxHosts         = 200
	MaxCount         = 10_000_000
	MaxDurationMS    = model.MaxDurationMS // shared with the controller check (TM-22)
	MaxHostLen       = 253
	maxLineBytes     = 16 << 20 // a longer debug line is skipped
	maxErrorBranches = 1000     // branches of artifact_errors
)

// Design choice: Spec 7.6 bounds the length of each string, not the count
// of the artifact error branches; the ingest keeps the first 1000 branches.

var hostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// validHost checks a host name of Spec 6.10: 253 characters or less, a DNS
// pattern. It returns the lowercase name.
func validHost(h string) (string, bool) {
	h = strings.ToLower(h)
	if h == "" || len(h) > MaxHostLen || !hostRe.MatchString(h) {
		return "", false
	}
	return h, true
}

// finishedLine holds the fields of the line "Repository finished"
// (renovate/lib/workers/repository/index.ts:L229-L240).
type finishedLine struct {
	status, result any
	durationMs     any
}

// hostCount is one entry of HTTP statistics or HTTP cache statistics.
type hostCount struct {
	host  string
	count int64
}

// dsCount is one entry of Datasource cache statistics.
type dsCount struct {
	datasource, registryHost, action string
	count                            int64
}

// artifactError is one item of the EE ArtifactErrors map (OA:L2637-L2651).
// The CLI type has no lockFile, so that EE field is absent (Spec 7.6).
type artifactError struct {
	FileName string `json:"fileName,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
}

// logFacts are the values that the ingest reads from the debug log or the
// stdout chunks.
type logFacts struct {
	finished       *finishedLine
	httpRequests   []hostCount // job_result.http_requests, in document order
	revalidated    []hostCount // HTTP cache statistics hits
	datasource     []dsCount
	contentCreated int64
	artifactErrors map[string][]artifactError
	errorBranches  []string // the keys of artifactErrors in document order
	// branchPrefix is config.branchPrefix of the first configuration line
	// with a string value (Spec 7.6 "Branch prefix", rule 1).
	branchPrefix string
	warnings     []string
	// storeErr is the error of a debug log that its store could not serve
	// on the last attempt of the task; the stdout chunks served the log
	// (loadLog). nil otherwise.
	storeErr error
}

func (f *logFacts) warn(s string) { f.warnings = append(f.warnings, s) }

// scanLog reads the JSON lines of a log. With finishedOnly, it reads only
// the line "Repository finished" (the stdout chunks, Spec 7.6).
func scanLog(r io.Reader, finishedOnly bool) (*logFacts, error) {
	f := &logFacts{artifactErrors: map[string][]artifactError{}}
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, tooLong, err := readLine(br)
		if tooLong {
			f.warn("a log line is longer than the limit; skipped")
		} else if len(line) > 0 {
			f.line(line, finishedOnly)
		}
		if errors.Is(err, io.EOF) {
			return f, nil
		}
		if err != nil {
			return f, err
		}
	}
}

// readLine reads one line without its end. A line above maxLineBytes is
// read to its end and dropped (tooLong).
func readLine(br *bufio.Reader) (line []byte, tooLong bool, err error) {
	var buf []byte
	for {
		chunk, err := br.ReadSlice('\n')
		if !tooLong {
			if len(buf)+len(chunk) > maxLineBytes {
				tooLong, buf = true, nil
			} else {
				buf = append(buf, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return bytes.TrimRight(buf, "\r\n"), tooLong, err
	}
}

var targets = [][]byte{
	[]byte(msgFinished), []byte(msgHTTPStats), []byte(msgHTTPCache), []byte(msgDatasource),
	[]byte(msgPRCreated), []byte(msgCommentAdded), []byte(msgIssueCreated), []byte(msgArtifactError),
	[]byte(msgRepoConfig), []byte(msgPackageConfig),
}

// line handles one JSON line. Only a line that contains one of the target
// messages is decoded; the msg field must equal the message.
func (f *logFacts) line(b []byte, finishedOnly bool) {
	hit := false
	for i, t := range targets {
		if (!finishedOnly || i == 0) && bytes.Contains(b, t) {
			hit = true
			break
		}
	}
	if !hit {
		return
	}
	v, err := Decode(b)
	if err != nil {
		f.warn("a log line does not decode: " + err.Error())
		return
	}
	rec, ok := v.(Object)
	if !ok {
		return
	}
	msg, _ := rec.String("msg")
	if finishedOnly && msg != msgFinished {
		return
	}
	switch msg {
	case msgFinished:
		st, _ := rec.Get("status")
		res, _ := rec.Get("result")
		dur, _ := rec.Get("durationMs")
		f.finished = &finishedLine{status: st, result: res, durationMs: dur}
	case msgHTTPStats:
		f.httpStats(rec)
	case msgHTTPCache:
		f.httpCache(rec)
	case msgDatasource:
		f.datasourceStats(rec)
	case msgPRCreated, msgCommentAdded, msgIssueCreated:
		if f.contentCreated < MaxCount {
			f.contentCreated++
		}
	case msgArtifactError:
		f.artifactErrorLine(rec)
	case msgRepoConfig, msgPackageConfig:
		if f.branchPrefix == "" {
			cfg, _ := rec.Object("config")
			f.branchPrefix, _ = cfg.String("branchPrefix")
		}
	}
}

// httpStats reads hosts.<host>.count of the line HTTP statistics
// (renovate/lib/util/stats.ts:L489-L558). The last line wins.
func (f *logFacts) httpStats(rec Object) {
	hosts, ok := rec.Object("hosts")
	if !ok {
		f.warn("HTTP statistics: hosts is not an object")
		return
	}
	f.httpRequests = nil
	seen := map[string]bool{}
	for _, m := range hosts {
		host, ok := validHost(m.Key)
		if !ok {
			f.warn("HTTP statistics: a host name fails the DNS check; dropped")
			continue
		}
		data, _ := m.Value.(Object)
		cv, _ := data.Get("count")
		n, ok := intIn(cv, 0, MaxCount)
		if !ok {
			f.warn("HTTP statistics: a count is not an integer from 0 to 10000000; dropped")
			continue
		}
		if seen[host] {
			continue
		}
		if len(f.httpRequests) == MaxHosts {
			f.warn("HTTP statistics: more than 200 hosts; the rest is dropped")
			break
		}
		seen[host] = true
		f.httpRequests = append(f.httpRequests, hostCount{host: host, count: n})
	}
}

// httpCache reads <origin>.<path>.hit of the line HTTP cache statistics
// (stats.ts:L658-L677): the members whose key is an origin URL.
func (f *logFacts) httpCache(rec Object) {
	sums := map[string]int64{}
	var order []string
	for _, m := range rec {
		paths, ok := m.Value.(Object)
		if !ok || !strings.Contains(m.Key, "://") {
			continue
		}
		u, err := url.Parse(m.Key)
		if err != nil {
			continue
		}
		host, ok := validHost(u.Hostname())
		if !ok {
			continue
		}
		for _, p := range paths {
			data, _ := p.Value.(Object)
			hv, _ := data.Get("hit")
			if n, ok := intIn(hv, 0, MaxCount); ok {
				if _, seen := sums[host]; !seen {
					order = append(order, host)
				}
				sums[host] = min(sums[host]+n, MaxCount)
			}
		}
	}
	for _, h := range order {
		if len(f.revalidated) == MaxHosts {
			break
		}
		f.revalidated = append(f.revalidated, hostCount{host: h, count: sums[h]})
	}
}

// datasourceStats reads <datasource>.<registryUrl>.hit, miss, set and skip
// of the line Datasource cache statistics (stats.ts:L369-L424).
func (f *logFacts) datasourceStats(rec Object) {
	for _, m := range rec {
		regs, ok := m.Value.(Object)
		if !ok || bunyanField[m.Key] || !datasourceRe.MatchString(m.Key) {
			continue
		}
		for _, reg := range regs {
			data, ok := reg.Value.(Object)
			if !ok {
				continue
			}
			u, err := url.Parse(reg.Key)
			if err != nil {
				continue
			}
			host, ok := validHost(u.Hostname())
			if !ok {
				continue
			}
			for _, action := range []string{"hit", "miss", "set", "skip"} {
				v, _ := data.Get(action)
				if n, ok := intIn(v, 0, MaxCount); ok && n > 0 {
					f.datasource = append(f.datasource, dsCount{datasource: m.Key, registryHost: host, action: action, count: n})
				}
			}
		}
	}
}

// datasourceRe is the form of a datasource name of the CLI, for example npm
// or github-releases.
var datasourceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`)

// bunyanField are the fields of each bunyan record of the CLI log.
var bunyanField = map[string]bool{
	"name": true, "hostname": true, "pid": true, "level": true, "logContext": true,
	"repository": true, "msg": true, "time": true, "v": true, "branch": true, "packageFile": true,
}

// artifactErrorLine reads logger.warn({ artifactErrors }, 'artifactErrors')
// (renovate/lib/workers/repository/update/branch/index.ts:L734-L738); the
// record has the field branch (Spec 7.6, EE-079).
func (f *logFacts) artifactErrorLine(rec Object) {
	branch, ok := rec.String("branch")
	if !ok || branch == "" {
		f.warn("artifactErrors: the line has no branch")
		return
	}
	// Design choice: PostgreSQL refuses U+0000 in jsonb (ST-14), and the
	// branch is a key of artifact_errors that is not redacted.
	if strings.ContainsRune(branch, 0) {
		f.warn("artifactErrors: the branch holds U+0000 and fails its check; the line is dropped")
		return
	}
	items, ok := rec.Get("artifactErrors")
	list, isList := items.([]any)
	if !ok || !isList {
		f.warn("artifactErrors: the field is not a list")
		return
	}
	var out []artifactError
	for _, it := range list {
		obj, ok := it.(Object)
		if !ok {
			continue
		}
		fileName, _ := obj.String("fileName")
		stderr, _ := obj.String("stderr")
		out = append(out, artifactError{FileName: redactCut(fileName), Stderr: redactCut(stderr)})
	}
	if _, seen := f.artifactErrors[branch]; !seen {
		if len(f.errorBranches) == maxErrorBranches {
			f.warn("artifactErrors: more than 1000 branches; the rest is dropped")
			return
		}
		f.errorBranches = append(f.errorBranches, branch)
	}
	f.artifactErrors[branch] = out
}
