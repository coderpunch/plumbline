//go:build cluster

package cluster

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
	"time"
)

// TestET11ConfigHash is the result check of ET-11 (Spec 12.2.6, Spec 10.5).
// The owner changes one value, applies layer 35, merges the h3xinfra-apps
// change and waits for the rollouts (README.md). Then all roles must report
// the SHA-256 of the one file in plumbline_config_info, and the alert
// PlumblineConfigMismatch must not have fired in the time since the apply
// (H3X_ET11_WINDOW, default 2h).
func TestET11ConfigHash(t *testing.T) {
	k := newKube(t)
	prom := need(t, envPromURL)[envPromURL]
	window, err := time.ParseDuration(getenvDefault(envET11Window, "2h"))
	if err != nil || window <= 0 {
		t.Fatalf("%s: %v", envET11Window, err)
	}

	// Spec 12.2.6 rule 2: both ConfigMaps hold the file, byte for byte.
	sys, _ := k.deployedConfig(t, systemNS)
	apps, _ := k.deployedConfig(t, appsNS)
	if !bytes.Equal(sys, apps) {
		t.Fatalf("the ConfigMaps %s of %s and %s differ", configMap, systemNS, appsNS)
	}
	sum := sha256.Sum256(sys)
	want := hex.EncodeToString(sum[:])

	series := promQuery(t, prom, "plumbline_config_info")
	roles := map[string]bool{}
	for _, s := range series {
		roles[s.Metric["role"]] = true
		if s.Metric["config_sha256"] != want {
			t.Errorf("role %s (%s) reports %s, want %s of the ConfigMap", s.Metric["role"], s.Metric["pod"], s.Metric["config_sha256"], want)
		}
	}
	// The roles of M1 (Spec 13.4.3); depot-http is M2.
	for _, r := range []string{"controller", "api", "webhook"} {
		if !roles[r] {
			t.Errorf("no plumbline_config_info series of the role %s", r)
		}
	}

	q := fmt.Sprintf(`max_over_time(ALERTS{alertname="PlumblineConfigMismatch",alertstate="firing"}[%ds])`, int(window.Seconds()))
	if fired := promQuery(t, prom, q); len(fired) > 0 {
		t.Errorf("PlumblineConfigMismatch fired in the last %s: %v", window, fired)
	}
}
