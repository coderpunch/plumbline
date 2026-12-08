package api

import (
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// Spec 7.4 live log stream rules and Spec 8.6 (M4 Q-48): the server closes
// each stream a fixed 4 minutes after its start, also while lines arrive, and
// the close sends no event. The description of streamJobLog must state this
// absolute close, not a close "after 4 minutes without an event", which
// reads as an idle timeout.
func TestStreamJobLogCloseWording(t *testing.T) {
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Description string `json:"description"`
		} `json:"paths"`
	}
	if err := yaml.Unmarshal([]byte(PlumblineV1), &doc); err != nil {
		t.Fatalf("api/plumbline-v1.yaml does not parse: %v", err)
	}
	var desc string
	for _, ops := range doc.Paths {
		for _, op := range ops {
			if op.OperationID == "streamJobLog" {
				desc = strings.Join(strings.Fields(op.Description), " ")
			}
		}
	}
	if desc == "" {
		t.Fatal("api/plumbline-v1.yaml has no description of streamJobLog")
	}
	if !strings.Contains(desc, "closes each stream 4 minutes after its start") || !strings.Contains(desc, "The close sends no event") {
		t.Errorf("streamJobLog does not state the absolute 4-minute close: %q", desc)
	}
	if strings.Contains(desc, "4 minutes without an event") {
		t.Errorf("streamJobLog states an idle close: %q", desc)
	}
}
