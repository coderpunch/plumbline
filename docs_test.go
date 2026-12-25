package plumbline

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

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
