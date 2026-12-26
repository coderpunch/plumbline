package queue

import (
	"os"
	"strings"
	"testing"
)

// TestBranchMergeSQLIsTheSpec: the enqueue upsert (Spec 3.3.2) and the merge
// of case B (Spec 3.3.8) are the statements of the spec byte for byte, with
// the bound of the merged checkedBranches list (ORDER BY b LIMIT 100).
func TestBranchMergeSQLIsTheSpec(t *testing.T) {
	b, err := os.ReadFile("../../docs/specification/03-data-model.md")
	if err != nil {
		t.Fatal(err)
	}
	spec := string(b)
	for name, sql := range map[string]string{"enqueueSQL (3.3.2)": enqueueSQL, "mergeSQL (3.3.8)": mergeSQL} {
		if !strings.Contains(spec, "```sql\n"+sql+";\n") {
			t.Errorf("%s is not the statement of the spec", name)
		}
	}
	// The spec returns t.*, the code the columns of taskRow.
	claim, _, _ := strings.Cut(taskClaimSQL, "RETURNING")
	if !strings.Contains(spec, "\n"+claim+"RETURNING t.*;\n") {
		t.Error("taskClaimSQL (3.3.10) is not the statement of the spec")
	}
}
