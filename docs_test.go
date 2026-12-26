package plumbline

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events/kafkacfg"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/store"
)

// specSection returns the text of the section of a specification file that
// starts at the heading line head and ends at the next heading of the same
// or a higher level.
func specSection(t *testing.T, file, head string) string {
	t.Helper()
	b, err := os.ReadFile("docs/specification/" + file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	s := string(b)
	i := strings.Index(s, "\n"+head+"\n")
	if i < 0 {
		t.Fatalf("%s has no heading %q", file, head)
	}
	s = s[i+1+len(head):]
	level := strings.Index(head, " ")
	for k := 1; k <= level; k++ {
		if j := strings.Index(s, "\n"+strings.Repeat("#", k)+" "); j >= 0 {
			s = s[:j]
		}
	}
	return s
}

// Spec 3.2.11: each `table.column` that a column rule after the DDL of
// Section 3.2.11 names is a column of that table in the DDL of Section 3.2
// (M5 review: the rule of M5 Q-18 named package_update_target instead of
// package_usage).
func TestSpecColumnRulesNameDDLColumns(t *testing.T) {
	ddl := specSection(t, "03-data-model.md", "## 3.2 PostgreSQL schema")
	columns := map[string]map[string]bool{}
	create := regexp.MustCompile(`(?s)CREATE TABLE (?:IF NOT EXISTS )?(?:plumbline\.)?([a-z_]+) \((.*?)\n\);`)
	for _, m := range create.FindAllStringSubmatch(ddl, -1) {
		cols := map[string]bool{}
		for _, line := range strings.Split(m[2], "\n") {
			if f := strings.Fields(line); len(f) > 1 {
				cols[f[0]] = true
			}
		}
		columns[m[1]] = cols
	}
	add := regexp.MustCompile(`ALTER TABLE (?:plumbline\.)?([a-z_]+)\s+ADD COLUMN (?:IF NOT EXISTS )?([a-z_]+)`)
	for _, m := range add.FindAllStringSubmatch(ddl, -1) {
		if columns[m[1]] != nil {
			columns[m[1]][m[2]] = true
		}
	}
	if len(columns["package_usage"]) == 0 || len(columns["package_update_target"]) == 0 {
		t.Fatalf("the DDL of Section 3.2 has no package index tables (%d tables)", len(columns))
	}

	rules := specSection(t, "03-data-model.md", "### 3.2.11 DDL: reporting, package index, security and events")
	rules = rules[strings.LastIndex(rules, "```"):]
	refs := regexp.MustCompile("`([a-z_]+)\\.([a-z_]+)`").FindAllStringSubmatch(rules, -1)
	checked := 0
	for _, m := range refs {
		cols, ok := columns[m[1]]
		if !ok {
			continue // not a table, e.g. a configuration key
		}
		checked++
		if !cols[m[2]] {
			t.Errorf("Section 3.2.11 names `%s.%s`, but the DDL of table %s has no column %s", m[1], m[2], m[1], m[2])
		}
	}
	if checked == 0 {
		t.Fatal("the column rules of Section 3.2.11 name no table column")
	}
}

// Spec 4.11.5 and M5 Q-74: ADR-039 records the severity rule of Section
// 4.11.5: the first CVSS vector that is present decides, and a present
// vector never falls through to the next vector.
func TestSpecADR039Severity(t *testing.T) {
	rule := strings.ToLower(strings.Join(strings.Fields(specSection(t, "04-discovery-scheduling.md", "### 4.11.5 Severity")), " "))
	adr := strings.ToLower(strings.Join(strings.Fields(specSection(t, "appendix-b-decisions.md", "## B.42 ADR-039 M5 implementation decisions")), " "))
	const never = "a present vector never falls through"
	if !strings.Contains(rule, never) {
		t.Fatalf("Section 4.11.5 does not say %q", never)
	}
	if !strings.Contains(adr, never) {
		t.Errorf("ADR-039 does not say %q (Section 4.11.5)", never)
	}
	if strings.Contains(adr, "vector that parses") {
		t.Error("ADR-039 says the first CVSS vector that parses decides; Section 4.11.5: the first vector that is present decides")
	}
}

// Spec 3.2.15 and Spec 3.7.3: the requiredSchema of plumbline-api that the
// newest migration section states is store.RequiredSchemaAPI, and the table
// of Section 3.7.3 allows a value below the schemaVersion of the release
// before.
func TestSpecRequiredSchemaAPI(t *testing.T) {
	sec := strings.Join(strings.Fields(specSection(t, "03-data-model.md", "### 3.2.15 Migration 0003 (M5)")), " ")
	m := regexp.MustCompile("The `requiredSchema` of `plumbline-api` (?:stays|is) ([0-9]+)").FindStringSubmatch(sec)
	if m == nil {
		t.Fatal("Section 3.2.15 does not state the requiredSchema of plumbline-api")
	}
	if n, _ := strconv.Atoi(m[1]); n != store.RequiredSchemaAPI {
		t.Errorf("Section 3.2.15 gives the requiredSchema of plumbline-api as %d, store.RequiredSchemaAPI is %d", n, store.RequiredSchemaAPI)
	}
	table := strings.Join(strings.Fields(specSection(t, "03-data-model.md", "### 3.7.3 Schema compatibility")), " ")
	if store.RequiredSchemaAPI < store.SchemaVersion-1 && !strings.Contains(table, "At most the `schemaVersion` of the release before") {
		t.Errorf("store.RequiredSchemaAPI is %d, below the schemaVersion of the release before, but the table of Section 3.7.3 requires that value", store.RequiredSchemaAPI)
	}
}

// specTable returns the body rows of the first Markdown table of text whose
// header row starts with the cell head. Each row is the list of its
// trimmed cells.
func specTable(t *testing.T, text, head string) [][]string {
	t.Helper()
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if !strings.HasPrefix(l, "| "+head+" |") || i+2 > len(lines) {
			continue
		}
		var rows [][]string
		for _, r := range lines[i+2:] { // after the separator row
			if !strings.HasPrefix(r, "|") {
				break
			}
			cells := strings.Split(strings.Trim(strings.TrimSpace(r), "|"), " | ")
			for k := range cells {
				cells[k] = strings.TrimSpace(cells[k])
			}
			rows = append(rows, cells)
		}
		return rows
	}
	t.Fatalf("no table with the header cell %q", head)
	return nil
}

// mdSection returns the text after the first heading line of text that
// contains title, up to the next heading of the same or a higher level, or
// "" without such a heading.
func mdSection(text, title string) string {
	lines := strings.Split(text, "\n")
	level := func(l string) int {
		n := len(l) - len(strings.TrimLeft(l, "#"))
		if n == 0 || !strings.HasPrefix(l[n:], " ") {
			return 0
		}
		return n
	}
	for i, l := range lines {
		lv := level(l)
		if lv == 0 || !strings.Contains(l, title) {
			continue
		}
		var out []string
		for _, n := range lines[i+1:] {
			if nl := level(n); nl > 0 && nl <= lv {
				break
			}
			out = append(out, n)
		}
		return strings.Join(out, "\n")
	}
	return ""
}

// Spec 3.3.3 and Spec 4.7.2: both tables give the not_before of an enqueue
// for each source. They name the same job reasons, and for each reason they
// agree on the delay: none, or random(0, spread) with the same spread
// setting. A bare "spread" in Section 3.3.3 is schedulers.spread (its
// scheduler fire row). M5 review spec-remediate-not-before: Section 3.3.3
// gave `remediate` the value now(), but Section 4.7.2, Section 4.11.2 and
// the scan (internal/remediate/scan) use now + random(0, spread) with the
// spread of the tenant of the repository.
func TestSpecNotBeforeTablesAgree(t *testing.T) {
	queue := specTable(t, specSection(t, "03-data-model.md", "### 3.3.3 Debounce, start spread and delays"), "Source of the entry")
	enqueue := specTable(t, specSection(t, "04-discovery-scheduling.md", "### 4.7.2 Enqueue (EE-044, EE-045, EE-047)"), "Producer")
	tick := regexp.MustCompile("`([a-z-]+)`")
	spreadKey := regexp.MustCompile(`schedulers\.[A-Za-z.]*spread`)
	delays := func(section string, rows [][]string) map[model.Reason]string {
		out := map[model.Reason]string{}
		for _, r := range rows {
			if len(r) < 2 {
				continue
			}
			form := "none"
			if strings.Contains(r[1], "random(0,") {
				keys := spreadKey.FindAllString(r[1], -1)
				slices.Sort(keys)
				form = strings.Join(slices.Compact(keys), ", ")
				if form == "" {
					form = "schedulers.spread"
				}
				if strings.Contains(r[1], "tenant") {
					form = "the spread of the tenant, else " + form
				}
			}
			for _, m := range tick.FindAllStringSubmatch(r[0], -1) {
				reason := model.Reason(m[1])
				if !reason.Valid() {
					continue // a task or scheduler name, e.g. `always`
				}
				if _, dup := out[reason]; dup {
					t.Errorf("Section %s names the reason %s in two rows", section, reason)
				}
				out[reason] = form
			}
		}
		return out
	}
	a, b := delays("3.3.3", queue), delays("4.7.2", enqueue)
	if _, ok := b[model.ReasonRemediate]; !ok || len(b) < 4 {
		t.Fatalf("the producer table of Section 4.7.2 does not name `remediate` or has few reasons: %v", b)
	}
	for _, reason := range model.Reasons {
		da, ina := a[reason]
		db, inb := b[reason]
		switch {
		case ina != inb:
			t.Errorf("reason %s: a row of Section 3.3.3 = %v, a row of Section 4.7.2 = %v", reason, ina, inb)
		case da != db:
			t.Errorf("reason %s: the delay of Section 3.3.3 is %q, the delay of Section 4.7.2 is %q", reason, da, db)
		}
	}
}

// Spec 3.2.14, Spec 3.2.15 and IN-16 (Spec 13.2, NFR-DATA-003): "The owner
// reviews it before the release (IN-16)". The record of the milestone of
// each migration section has the IN-16 checklist of the file and names
// IT-01 for the new schema (Spec 3.2.15: "IT-01 runs the binary set of M4
// against schema 3"). Each DROP of the file is in the checklist with the
// backup check, and the deploy steps of the record check the backup before
// the update (Spec 3.7.5 step 1) and name the IN-16 review. M5 review
// m5-in16-record: the M5 record had no IN-16 checklist for 0003, which
// drops remediate_state.
func TestMilestoneRecordsReviewMigrations(t *testing.T) {
	b, err := os.ReadFile("docs/specification/03-data-model.md")
	if err != nil {
		t.Fatal(err)
	}
	heads := regexp.MustCompile(`(?m)^### (3\.2\.\d+ Migration (\d{4}) \((M\d+)\))$`).FindAllStringSubmatch(string(b), -1)
	if len(heads) < 2 {
		t.Fatalf("Section 3.2 has %d migration sections, want at least 2 (0002 and 0003)", len(heads))
	}
	drop := regexp.MustCompile(`(?m)^DROP TABLE ([a-z_.]+);`)
	for _, h := range heads {
		sec := specSection(t, "03-data-model.md", "### "+h[1])
		if !strings.Contains(sec, "(IN-16)") {
			t.Errorf("Section %s does not ask for the IN-16 review", h[1])
			continue
		}
		version, _ := strconv.Atoi(h[2])
		file := "docs/milestones/" + h[3] + ".md"
		rb, err := os.ReadFile(file)
		if err != nil {
			t.Errorf("Section %s: %v", h[1], err)
			continue
		}
		record := string(rb)
		list := mdSection(record, "IN-16: Migration "+h[2])
		if list == "" {
			t.Errorf("%s has no checklist \"IN-16: Migration %s\" (Section %s)", file, h[2], h[1])
			continue
		}
		if !strings.Contains(record, fmt.Sprintf("IT-01 (schema %d", version)) {
			t.Errorf("%s does not name IT-01 (schema %d) (Section %s)", file, version, h[1])
		}
		for _, d := range drop.FindAllStringSubmatch(sec, -1) {
			if !strings.Contains(list, "DROP TABLE "+d[1]) {
				t.Errorf("the IN-16 checklist of %s does not name the step DROP TABLE %s", file, d[1])
			}
		}
		if !strings.Contains(list, "backup") {
			t.Errorf("the IN-16 checklist of %s has no backup check (Section 3.7.5 step 1)", file)
		}
		for _, line := range strings.Split(record, "\n") {
			if strings.Contains(line, "| Reviews: ") && !strings.Contains(line, "IN-16") {
				t.Errorf("%s: the review step does not name IN-16: %.60s", file, line)
			}
			if strings.Contains(line, fmt.Sprintf("Apply migration %d", version)) && !strings.Contains(line, "backup") {
				t.Errorf("%s: the update step of migration %d has no backup check (Section 3.7.5 step 1): %.60s", file, version, line)
			}
		}
	}
}

// thousands writes n with a comma between each group of three digits, as
// the specification writes large numbers.
func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// Spec 7.9 "Poison items" and Spec 10.10.11: the runbook gives the poison
// rule of Section 7.9. The kafka sink sends a refused batch again in
// smaller groups, down to one record; the publisher skips a record that is
// refused alone at once, with no attempts, and delivers the other records.
// A message_too_large code also comes from the batch limit of the client,
// which the runbook states as the limit of the client of the kafka sink,
// with every key of Section 7.9 set. M5 review runbook-poison-text: the
// runbook said that the publisher drops the item "after its attempts".
func TestSpecRunbookKafkaPoison(t *testing.T) {
	runbook := norm(specSection(t, "10-operations.md", "### 10.10.11 Event backlog or lost events (`PlumblineEventsBacklog`, `PlumblineEventsDropped`)"))
	publisher := norm(specSection(t, "07-api-reporting-events.md", "### Publisher"))
	const split = "down to one record"
	if !strings.Contains(publisher, split) {
		t.Fatalf("Section 7.9 (Publisher) does not say %q", split)
	}
	for _, want := range []string{split, "at once", "message_too_large", "max.message.bytes", "The other records of the batch are delivered"} {
		if !strings.Contains(runbook, want) {
			t.Errorf("Section 10.10.11 does not say %q (Section 7.9 Poison items)", want)
		}
	}
	if strings.Contains(runbook, "after its attempts") {
		t.Error("Section 10.10.11 says that the publisher drops a poison item after its attempts; Section 7.9 skips it at once")
	}

	// The non-secret keys of Section 7.9 with values that are not the
	// defaults (security.protocol plaintext: the TLS and SASL keys need
	// files or credentials and set no size).
	global := map[string]string{"metadata.broker.list": "kafka-0:9092", "client.id": "docs", "security.protocol": "plaintext",
		"compression.codec": "zstd", "enable.idempotence": "false", "queue.buffering.max.ms": "50"}
	topic := map[string]string{"request.required.acks": "1", "message.timeout.ms": "60000", "compression.codec": "inherit"}
	opts, err := kafkacfg.Build(config.EventsKafka{ProducerGlobalConfig: global, TopicConfig: topic, Topic: "plumbline-events"},
		config.KafkaSecrets{}, kafkacfg.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cl, err := kgo.NewClient(opts...)
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	limit, ok := cl.OptValue(kgo.ProducerBatchMaxBytes).(int32)
	if !ok || limit <= 0 {
		t.Fatalf("the batch limit of the client = %v", cl.OptValue(kgo.ProducerBatchMaxBytes))
	}
	if want := thousands(int64(limit)) + " bytes"; !strings.Contains(runbook, want) {
		t.Errorf("Section 10.10.11 does not state the batch limit of the client of the kafka sink, %s", want)
	}
}

// Spec 3.7.1 (`NNNN_<name>.sql` in internal/migrations/): each migration
// file name that the specification or a milestone record cites is a file of
// internal/migrations, and Section 3 names each file. M5 review
// spec-0001-name: Section 3.2.11 and Section 3.2.12 named
// `0001_initial.sql`; the file is 0001_init.sql.
func TestSpecMigrationFileNames(t *testing.T) {
	entries, err := os.ReadDir("internal/migrations")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]bool{}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") {
			files[e.Name()] = true
		}
	}
	if len(files) < 3 {
		t.Fatalf("internal/migrations has %d SQL files", len(files))
	}
	name := regexp.MustCompile(`\b[0-9]{4}_[a-z0-9_]+\.sql\b`)
	named := map[string]bool{}
	for _, dir := range []string{"docs/specification", "docs/milestones"} {
		mds, err := filepath.Glob(dir + "/*.md")
		if err != nil || len(mds) == 0 {
			t.Fatalf("%s: %d files (%v)", dir, len(mds), err)
		}
		for _, f := range mds {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for n, line := range strings.Split(string(b), "\n") {
				for _, m := range name.FindAllString(line, -1) {
					if !files[m] {
						t.Errorf("%s:%d cites %s, which is not a file of internal/migrations", f, n+1, m)
					}
					if filepath.Base(f) == "03-data-model.md" {
						named[m] = true
					}
				}
			}
		}
	}
	for f := range files {
		if !named[f] {
			t.Errorf("Section 3 (03-data-model.md) names no migration file %s", f)
		}
	}
}

// norm collapses each run of white space of s into one space.
func norm(s string) string { return strings.Join(strings.Fields(s), " ") }

// specRow returns the cells after the first cell of the table row of text
// whose first cell is first, joined with " | ".
func specRow(t *testing.T, text, first string) string {
	t.Helper()
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, "| "+first+" | ") {
			cells := strings.Split(strings.Trim(strings.TrimSpace(l), "|"), " | ")
			return strings.TrimSpace(strings.Join(cells[1:], " | "))
		}
	}
	t.Fatalf("no table row with the first cell %q", first)
	return ""
}

// adr039Decisions returns the bullets of the Decision list of ADR-039
// (B.42), each with the white space collapsed.
func adr039Decisions(t *testing.T) []string {
	t.Helper()
	adr := specSection(t, "appendix-b-decisions.md", "## B.42 ADR-039 M5 implementation decisions")
	i, j := strings.Index(adr, "- **Decision.**"), strings.Index(adr, "- **Alternatives.**")
	if i < 0 || j < i {
		t.Fatal("ADR-039 has no Decision list before its Alternatives")
	}
	var out []string
	for _, b := range strings.Split(adr[i:j], "\n  - ")[1:] {
		out = append(out, norm(b))
	}
	if len(out) == 0 {
		t.Fatal("the Decision list of ADR-039 has no bullet")
	}
	return out
}

// adr039Decision returns the bullet of the Decision list of ADR-039 that
// contains text; there must be exactly one.
func adr039Decision(t *testing.T, text string) string {
	t.Helper()
	var found []string
	for _, b := range adr039Decisions(t) {
		if strings.Contains(b, text) {
			found = append(found, b)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d bullets of the Decision list of ADR-039 contain %q, want 1", len(found), text)
	}
	return found[0]
}

// sentence returns the first sentence of text that contains part, or "".
func sentence(text, part string) string {
	for _, s := range strings.Split(text, ". ") {
		if strings.Contains(s, part) {
			return s
		}
	}
	return ""
}

// retentionStatements returns the SQL of each step of controllerSteps in
// internal/retention/controller.go by the name of its target constant. The
// steps are not exported, so the test reads them with the Go parser.
func retentionStatements(t *testing.T) map[string]string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "internal/retention/controller.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.VAR {
			continue
		}
		for _, s := range g.Specs {
			v, ok := s.(*ast.ValueSpec)
			if !ok || len(v.Names) != 1 || v.Names[0].Name != "controllerSteps" || len(v.Values) != 1 {
				continue
			}
			list, ok := v.Values[0].(*ast.CompositeLit)
			if !ok {
				t.Fatal("controllerSteps is not a composite literal")
			}
			for _, e := range list.Elts {
				st, ok := e.(*ast.CompositeLit)
				if !ok {
					continue
				}
				var target, sql string
				for _, field := range st.Elts {
					kv, ok := field.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					key, _ := kv.Key.(*ast.Ident)
					switch {
					case key == nil:
					case key.Name == "target":
						if id, ok := kv.Value.(*ast.Ident); ok {
							target = id.Name
						}
					case key.Name == "sql":
						if lit, ok := kv.Value.(*ast.BasicLit); ok && lit.Kind == token.STRING {
							if sql, err = strconv.Unquote(lit.Value); err != nil {
								t.Fatalf("the sql of a step: %v", err)
							}
						}
					}
				}
				if target != "" && sql != "" {
					out[target] = sql
				}
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("internal/retention/controller.go has no step with a target and a sql in controllerSteps")
	}
	return out
}

// Spec 3.6.2 and Spec 3.6.3: each cleanup statement that Section 3.6.3 gives
// is the statement of the controller (internal/retention), apart from the
// white space and the parameters that the comments of the code name: $1 of
// the stdout chunks is retention.liveLogChunkDays, $1 of the outbox is
// retention.eventOutboxDays (Section 9.2; Section 3.6.3 writes the initial
// values), and $1 of pool_check is $3 of Section 3.6.3. Thus a statement
// of the specification returns what the runner reads: the number of the
// deleted rows of a batch, because the runner repeats a statement until a
// batch deletes no row, and for the outbox the pending_sinks of each
// deleted row, because the retention counts each entry that names a sink
// of the typed stream of the configuration for that sink, and no entry of
// a removed sink (Section 3.6.2, ADR-039). M5 review spec-363-lost-sql: the
// outbox statement of Section 3.6.3 counted the rows with a pending sink,
// with no sink and with the entries of removed sinks, and the stdout chunk
// statement gave no number of deleted rows.
func TestSpecRetentionSQLIsTheCode(t *testing.T) {
	sec := specSection(t, "03-data-model.md", "### 3.6.3 Cleanup SQL")
	i := strings.Index(sec, "```sql\n")
	if i < 0 {
		t.Fatal("Section 3.6.3 has no SQL block")
	}
	block := sec[i+len("```sql\n"):]
	block = block[:strings.Index(block, "```")]
	block = regexp.MustCompile(`--[^\n]*`).ReplaceAllString(block, "")
	var spec []string
	for _, s := range strings.Split(block, ";") {
		if s = norm(s); s != "" {
			spec = append(spec, s)
		}
	}
	def := config.Defaults().Retention
	code := retentionStatements(t)
	for _, c := range []struct{ target, param, value string }{
		{"TargetJobHistory", "", ""},
		{"TargetJobLogChunk", "THEN make_interval(days => $1)", fmt.Sprintf("THEN interval '%d days'", def.LiveLogChunkDays)},
		{"TargetSchedulerFire", "", ""},
		{"TargetPoolCheck", "$1::text[]", "$3::text[]"},
		{"TargetEventOutbox", "make_interval(days => $1)", fmt.Sprintf("interval '%d days'", def.EventOutboxDays)},
		{"TargetRepoCache", "", ""},
		{"TargetRepo", "", ""},
		{"TargetOrg", "", ""},
	} {
		sql, ok := code[c.target]
		if !ok {
			t.Errorf("controllerSteps has no step %s", c.target)
			continue
		}
		if c.param != "" {
			if !strings.Contains(sql, c.param) {
				t.Errorf("the statement of %s has no %s", c.target, c.param)
				continue
			}
			sql = strings.Replace(sql, c.param, c.value, 1)
		}
		if !slices.Contains(spec, norm(sql)) {
			t.Errorf("the statement of %s is not a statement of Section 3.6.3:\n%s", c.target, norm(sql))
		}
	}
}

// Spec 10.9.4 (row api.egressHosts) and Spec 12.4.5: both sections state the
// same render rule for the S3 log store (ADR-039). With logStore.type s3 and
// networkPolicies.enabled, the S3 host on the port of the endpoint must be
// covered by the "Covered" rule, which also takes an api.egressEndpoints
// entry for a <service>.<namespace>.svc host; without a known S3 host the
// render fails only when api.egressHosts and api.egressEndpoints are both
// empty; an IPv4 endpoint host fails the render. M5 review
// spec-1245-s3-rule: Section 12.4.5 said that the render fails when
// api.egressHosts is empty or does not have the S3 host.
func TestSpecS3EgressRuleAgrees(t *testing.T) {
	row := norm(specRow(t, specSection(t, "10-operations.md", "### 10.9.4 Chart values reference (ADR-027)"), "`api.egressHosts`"))
	const head = "- `plumbline-api` also gets egress by `toFQDNs` to the entries of `api.egressHosts`"
	var bullet string
	for _, l := range strings.Split(specSection(t, "12-h3xinfra-deployment.md", "### 12.4.5 Network policies of `plumbline`"), "\n") {
		if strings.HasPrefix(l, head) {
			bullet = norm(l)
		}
	}
	if bullet == "" {
		t.Fatalf("Section 12.4.5 has no bullet %q", head)
	}
	for _, r := range []struct{ name, re string }{
		{"the condition", "With `logStore\\.type: s3` and `networkPolicies\\.enabled`, the render"},
		{"the port of the S3 host", `the S3 host of the inline configuration,? on the port of the endpoint`},
		{"the \"Covered\" rule", `"Covered" rule`},
		{"an api.egressEndpoints entry for a <service>.<namespace>.svc host", "`<service>\\.<namespace>\\.svc` or `<service>\\.<namespace>\\.svc\\.cluster\\.local`, an `api\\.egressEndpoints` entry with that namespace and port"},
		{"the rule without a known S3 host", "`api\\.egressEndpoints` are both empty"},
		{"the IPv4 endpoint host", "the host of `logStore\\.s3\\.endpoint` is an IPv4 address, the render fails"},
		{"ADR-039", `ADR-039`},
	} {
		re := regexp.MustCompile(r.re)
		if !re.MatchString(row) {
			t.Fatalf("the row api.egressHosts of Section 10.9.4 does not state %s (%s)", r.name, r.re)
		}
		if !re.MatchString(bullet) {
			t.Errorf("Section 12.4.5 does not state %s of the S3 render rule of Section 10.9.4 (%s)", r.name, r.re)
		}
	}
	if strings.Contains(bullet, "fails when the list is empty") {
		t.Error("Section 12.4.5 says that the render fails when api.egressHosts is empty; an api.egressEndpoints entry can cover the S3 host (Section 10.9.4)")
	}
}

// Spec 9.8 CHK-23 and M5 decision Q-68: ADR-039, which the remediate part of
// CHK-23 cites as its design decision, records that part. One sentence of a
// Decision bullet names CHK-23 and each setting that the start needs when
// the remediate scheduler is on for a tenant, and the same bullet records
// the later option that relaxes the start problem: an index write for
// remediate whatever the API switches say. M5 review adr039-q68: ADR-039 had
// no record of the start problem and no later option.
func TestSpecADR039RemediatePrerequisites(t *testing.T) {
	row := specRow(t, specSection(t, "09-configuration.md", "## 9.8 Checks at start"), "CHK-23")
	const on = "When the remediate scheduler is on for any tenant"
	i := strings.Index(row, on)
	if i < 0 {
		t.Fatalf("CHK-23 has no remediate part (%q)", on)
	}
	part := row[i:]
	if !strings.Contains(part, "ADR-039") {
		t.Fatal("the remediate part of CHK-23 does not cite ADR-039")
	}
	bullet := adr039Decision(t, on)
	rule := sentence(bullet, on)
	if !strings.Contains(rule, "CHK-23") {
		t.Errorf("the sentence of ADR-039 that starts %q does not name CHK-23: %q", on, rule)
	}
	n := 0
	for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(part, -1) {
		if !strings.ContainsAny(m[1], "./:") {
			continue // a value, for example `true`
		}
		n++
		if !strings.Contains(rule, m[0]) {
			t.Errorf("the sentence of ADR-039 that starts %q does not name %s, a setting of the remediate part of CHK-23", on, m[0])
		}
	}
	if n < 5 {
		t.Fatalf("the remediate part of CHK-23 names %d settings, want at least 5", n)
	}
	const later = "whatever the API switches say"
	if !strings.Contains(bullet, later) {
		t.Errorf("the bullet of ADR-039 for the remediate part of CHK-23 does not record the later option %q (M5 Q-68)", later)
	}
}

// Spec 7.7 "Index writes" and ADR-039: the caps of the package index are the
// caps of internal/pkgindex, and ADR-039 states them as Section 7.7 does: at
// most MaxUsages usages for each repository, and at most MaxTargets update
// targets with at most MaxTargetBytes of text values for each usage. M5
// review adr039-target-cap: ADR-039 gave 1000 targets for each repository.
func TestSpecPackageIndexCaps(t *testing.T) {
	if pkgindex.MaxTargetBytes%(1<<20) != 0 {
		t.Fatalf("pkgindex.MaxTargetBytes is %d, not a whole number of MiB", pkgindex.MaxTargetBytes)
	}
	caps := fmt.Sprintf("A repository has at most %d usages. A usage has at most %d update targets, and the text values of its update targets have at most %d MiB together.",
		pkgindex.MaxUsages, pkgindex.MaxTargets, pkgindex.MaxTargetBytes>>20)
	if !strings.Contains(norm(specSection(t, "07-api-reporting-events.md", "### Index writes (EE-156, U-30)")), caps) {
		t.Errorf("Section 7.7 \"Index writes\" does not state the caps of internal/pkgindex: %q", caps)
	}
	if !strings.Contains(adr039Decision(t, "Package index:"), caps) {
		t.Errorf("the bullet \"Package index\" of ADR-039 does not state the caps of Section 7.7: %q", caps)
	}
	if m := regexp.MustCompile(`(?i)\btargets[^.;]* for each repository`).FindString(strings.Join(adr039Decisions(t), " ")); m != "" {
		t.Errorf("ADR-039 caps the update targets for each repository (%q); Section 7.7 caps them for each usage", m)
	}
}
