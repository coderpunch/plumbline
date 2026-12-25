package plumbline

import (
	"regexp"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/coderpunch/plumbline/api"
)

// Spec 8.6 About rules and Spec 11.10.3 items 1, 3 and 8: the binary embeds
// the MIT license of Plumbline and THIRD_PARTY_NOTICES.md for the About
// page.
func TestLegalFiles(t *testing.T) {
	if !strings.HasPrefix(License, "MIT License\n") || !strings.Contains(License, "Permission is hereby granted, free of charge") {
		t.Errorf("License is not the MIT license text: %.60q", License)
	}
	if !strings.HasPrefix(ThirdPartyNotices, "# Third-party notices") {
		t.Errorf("ThirdPartyNotices starts with %.40q", ThirdPartyNotices)
	}
}

// Spec 7.4 (the contract file has the version 1.3.0 at M4) and Spec 8.6
// About row, Spec 11.10.3 item 5: the About page shows
// THIRD_PARTY_NOTICES.md, so a version of the contract file that the notice
// names is the info.version of api/plumbline-v1.yaml.
func TestNoticeContractVersion(t *testing.T) {
	var contract struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
	}
	if err := yaml.Unmarshal([]byte(api.PlumblineV1), &contract); err != nil || contract.Info.Version == "" {
		t.Fatalf("read info.version of api/plumbline-v1.yaml: %v", err)
	}
	notice := strings.Join(strings.Fields(ThirdPartyNotices), " ")
	if !strings.Contains(notice, "`api/plumbline-v1.yaml`") {
		t.Fatal("THIRD_PARTY_NOTICES.md does not name the contract file api/plumbline-v1.yaml")
	}
	re := regexp.MustCompile("`api/plumbline-v1\\.yaml` \\(version ([^)]*)\\)")
	for _, m := range re.FindAllStringSubmatch(notice, -1) {
		if m[1] != contract.Info.Version {
			t.Errorf("THIRD_PARTY_NOTICES.md names the contract file version %s, api/plumbline-v1.yaml has %s", m[1], contract.Info.Version)
		}
	}
}
