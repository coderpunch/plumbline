package dispatch

import (
	"bufio"
	"os"
	"regexp"
	"strings"
	"testing"
)

const testImageDigest = "@sha256:4f9a0d3c2b1e8f7a6d5c4b3a29180f7e6d5c4b3a29180f7e6d5c4b3a29180f7e"

func imageLabels(protocol, version string) map[string]string {
	return map[string]string{LabelJobProtocol: protocol, LabelRenovateVersion: version}
}

// TestCheckImage: the three conditions of Spec 5.3.2 step 3 (EE-061,
// U-38): the job protocol of the release, a supported CLI major, and a tag
// equal to the label.
func TestCheckImage(t *testing.T) {
	const ref = "ghcr.io/coderpunch/plumbline-job:45.3.2" + testImageDigest
	cases := []struct {
		name   string
		ref    string
		labels map[string]string
		ok     bool
	}{
		{"usable", ref, imageLabels("1", "45.3.2"), true},
		{"full variant", "ghcr.io/coderpunch/plumbline-job:45.3.2-full" + testImageDigest, imageLabels("1", "45.3.2"), true},
		{"other job protocol", ref, imageLabels("2", "45.3.2"), false},
		{"no job protocol", ref, map[string]string{LabelRenovateVersion: "45.3.2"}, false},
		{"unsupported major", "ghcr.io/coderpunch/plumbline-job:44.258.1" + testImageDigest, imageLabels("1", "44.258.1"), false},
		{"tag differs from the label (stub tag 0.0.0)", "ghcr.io/coderpunch/plumbline-job:0.0.0" + testImageDigest, imageLabels("1", "45.3.2"), false},
		{"no tag", "ghcr.io/coderpunch/plumbline-job" + testImageDigest, imageLabels("1", "45.3.2"), false},
		{"no version label", ref, map[string]string{LabelJobProtocol: "1"}, false},
		{"version label not x.y.z", "ghcr.io/coderpunch/plumbline-job:45.3" + testImageDigest, imageLabels("1", "45.3"), false},
		{"version label with a leading zero", ref, imageLabels("1", "045.3.2"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := CheckImage(c.ref, c.labels); (err == nil) != c.ok {
				t.Errorf("CheckImage = %v, want ok %v", err, c.ok)
			}
		})
	}
}

// TestImageCheckOfTheDockerfiles: the job image and the stub job image pass
// the check of Spec 5.3.2 with the tag of their build line and the labels
// of their Dockerfile (Spec 5.3.1, Spec 13.1.2). A digest pins the
// reference, as the admission pattern requires (Spec 5.8.1).
func TestImageCheckOfTheDockerfiles(t *testing.T) {
	for _, path := range []string{"../../images/job/Dockerfile", "../../images/job-stub/Dockerfile"} {
		t.Run(path, func(t *testing.T) {
			ref, lbl := readDockerfile(t, path)
			if err := CheckImage(ref+testImageDigest, lbl); err != nil {
				t.Errorf("image check: %v", err)
			}
		})
	}
}

var (
	buildTagRe = regexp.MustCompile(`-t (ghcr\.io/coderpunch/plumbline-job:\S+)`)
	labelRe    = regexp.MustCompile(`([a-z0-9./-]+)="([^"]*)"`)
)

// readDockerfile returns the image reference of the build line in the
// header comment and the labels of the LABEL instruction.
func readDockerfile(t *testing.T, path string) (string, map[string]string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var ref string
	lbl := map[string]string{}
	inLabel := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if m := buildTagRe.FindStringSubmatch(line); m != nil && strings.HasPrefix(line, "#") {
			ref = m[1]
		}
		if strings.HasPrefix(line, "LABEL ") {
			inLabel = true
		}
		if inLabel {
			for _, m := range labelRe.FindAllStringSubmatch(line, -1) {
				lbl[m[1]] = m[2]
			}
			inLabel = strings.HasSuffix(strings.TrimSpace(line), `\`)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if ref == "" || len(lbl) == 0 {
		t.Fatalf("%s: no build reference (%q) or no labels (%v)", path, ref, lbl)
	}
	return ref, lbl
}
