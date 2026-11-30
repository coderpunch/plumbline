package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// layoutBuilder writes a minimal OCI image layout for the tests.
type layoutBuilder struct {
	t   *testing.T
	dir string
}

func newLayout(t *testing.T) *layoutBuilder {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "blobs", "sha256"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return &layoutBuilder{t: t, dir: dir}
}

func (b *layoutBuilder) blob(mediaType string, v any) descriptor {
	b.t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		b.t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	d := "sha256:" + hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(b.dir, "blobs", "sha256", hex.EncodeToString(sum[:])), raw, 0o644); err != nil {
		b.t.Fatal(err)
	}
	return descriptor{MediaType: mediaType, Digest: d, Size: int64(len(raw))}
}

func (b *layoutBuilder) image(arch string, labels map[string]string) descriptor {
	cfg := map[string]any{"os": "linux", "architecture": arch, "config": map[string]any{"Labels": labels}}
	c := b.blob("application/vnd.oci.image.config.v1+json", cfg)
	return b.blob(mediaOCIManifest, map[string]any{
		"schemaVersion": 2, "mediaType": mediaOCIManifest, "config": c, "layers": []any{},
	})
}

func (b *layoutBuilder) index(children ...descriptor) descriptor {
	return b.blob(mediaOCIIndex, map[string]any{"schemaVersion": 2, "mediaType": mediaOCIIndex, "manifests": children})
}

func (b *layoutBuilder) top(entries ...descriptor) string {
	b.t.Helper()
	raw, err := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": mediaOCIIndex, "manifests": entries})
	if err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.dir, "index.json"), raw, 0o644); err != nil {
		b.t.Fatal(err)
	}
	return b.dir
}

func jobLabels(extra map[string]string) map[string]string {
	l := map[string]string{
		"plumbline.h3x.cat/renovate-version": "45.3.2",
		"plumbline.h3x.cat/job-protocol":     "1",
		"plumbline.h3x.cat/release":          "1.0.0",
		"org.opencontainers.image.version":   "45.3.2",
		"org.opencontainers.image.licenses":  "AGPL-3.0-only",
	}
	for k, v := range extra {
		l[k] = v
	}
	return l
}

func withPlatform(d descriptor, arch string) descriptor {
	d.Platform = &platform{OS: "linux", Architecture: arch}
	return d
}

// TestCheck: the release guard of Spec 5.3.6 / Spec 13.1.2 (DT-01, ADR-035).
func TestCheck(t *testing.T) {
	jobReq := map[string]string{
		"plumbline.h3x.cat/renovate-version": "45.3.2",
		"org.opencontainers.image.version":   "45.3.2",
		"plumbline.h3x.cat/job-protocol":     "1",
		"plumbline.h3x.cat/release":          "1.0.0",
	}
	tests := []struct {
		name    string
		build   func(b *layoutBuilder) string
		opts    Options
		want    int    // exit code of run
		wantErr string // part of stderr
	}{
		{
			name:  "real job image accepted",
			build: func(b *layoutBuilder) string { return b.top(b.image("amd64", jobLabels(nil))) },
			opts:  Options{Platforms: []string{"linux/amd64"}, Labels: jobReq},
			want:  0,
		},
		{
			// Spec 5.3.6: refuse an image with the label plumbline.h3x.cat/stub="true".
			name: "stub job image refused",
			build: func(b *layoutBuilder) string {
				return b.top(b.image("amd64", jobLabels(map[string]string{StubLabel: "true", "plumbline.h3x.cat/release": "0.0.0"})))
			},
			opts:    Options{Platforms: []string{"linux/amd64"}},
			want:    1,
			wantErr: `plumbline.h3x.cat/stub="true"`,
		},
		{
			name: "stub label with another value refused",
			build: func(b *layoutBuilder) string {
				return b.top(b.image("amd64", jobLabels(map[string]string{StubLabel: "True"})))
			},
			want:    1,
			wantErr: "stub job image is never pushed",
		},
		{
			name: "stub label in one platform of a multi-platform index refused",
			build: func(b *layoutBuilder) string {
				return b.top(b.index(
					withPlatform(b.image("amd64", map[string]string{"org.opencontainers.image.version": "1.0.0"}), "amd64"),
					withPlatform(b.image("arm64", map[string]string{"org.opencontainers.image.version": "1.0.0", StubLabel: "true"}), "arm64"),
				))
			},
			want:    1,
			wantErr: "(linux/arm64) has the label plumbline.h3x.cat/stub",
		},
		{
			name: "stub label in a nested index refused",
			build: func(b *layoutBuilder) string {
				return b.top(b.index(b.index(withPlatform(b.image("amd64", map[string]string{StubLabel: "true"}), "amd64"))))
			},
			want:    1,
			wantErr: StubLabel,
		},
		{
			name: "stub label on an attestation manifest refused",
			build: func(b *layoutBuilder) string {
				att := b.image("unknown", map[string]string{StubLabel: "true"})
				att.Annotations = map[string]string{annotationRefType: attestationRefType}
				return b.top(b.index(withPlatform(b.image("amd64", nil), "amd64"), att))
			},
			want:    1,
			wantErr: "attestation manifest",
		},
		{
			name: "server image with two platforms accepted",
			build: func(b *layoutBuilder) string {
				l := map[string]string{"org.opencontainers.image.version": "1.0.0"}
				att := b.image("unknown", nil)
				att.Annotations = map[string]string{annotationRefType: attestationRefType}
				return b.top(b.index(withPlatform(b.image("amd64", l), "amd64"), withPlatform(b.image("arm64", l), "arm64"), att))
			},
			opts: Options{Platforms: []string{"linux/arm64", "linux/amd64"}, Labels: map[string]string{"org.opencontainers.image.version": "1.0.0"}},
			want: 0,
		},
		{
			name:    "missing platform refused",
			build:   func(b *layoutBuilder) string { return b.top(b.index(withPlatform(b.image("amd64", nil), "amd64"))) },
			opts:    Options{Platforms: []string{"linux/amd64", "linux/arm64"}},
			want:    1,
			wantErr: "platforms are linux/amd64, want linux/amd64,linux/arm64",
		},
		{
			// Spec 5.3.1: renovate-version equals the inherited image version and the tag.
			name: "wrong version label refused",
			build: func(b *layoutBuilder) string {
				return b.top(b.image("amd64", jobLabels(map[string]string{"org.opencontainers.image.version": "45.3.1"})))
			},
			opts:    Options{Labels: jobReq},
			want:    1,
			wantErr: `label org.opencontainers.image.version is "45.3.1", want "45.3.2"`,
		},
		{
			// Spec 5.3.2 step 1 and the job image pins of Spec 5.2, 9.2, 10.9.1
			// and 12.10 (an index digest): -require-index refuses a layout
			// whose single entry is a plain image manifest.
			name:    "plain manifest refused with -require-index",
			build:   func(b *layoutBuilder) string { return b.top(b.image("amd64", jobLabels(nil))) },
			opts:    Options{Platforms: []string{"linux/amd64"}, Labels: jobReq, RequireIndex: true},
			want:    1,
			wantErr: "not an image index",
		},
		{
			name: "job image index with an attestation manifest accepted with -require-index",
			build: func(b *layoutBuilder) string {
				att := b.image("unknown", nil)
				att.Annotations = map[string]string{annotationRefType: attestationRefType}
				return b.top(b.index(withPlatform(b.image("amd64", jobLabels(nil)), "amd64"), att))
			},
			opts: Options{Platforms: []string{"linux/amd64"}, Labels: jobReq, RequireIndex: true},
			want: 0,
		},
		{
			name:    "two entries in index.json is a read error",
			build:   func(b *layoutBuilder) string { return b.top(b.image("amd64", nil), b.image("arm64", nil)) },
			want:    2,
			wantErr: "index.json has 2 entries",
		},
		{
			name: "tampered blob is a read error",
			build: func(b *layoutBuilder) string {
				d := b.image("amd64", nil)
				dir := b.top(d)
				p := filepath.Join(dir, "blobs", "sha256", strings.TrimPrefix(d.Digest, "sha256:"))
				if err := os.WriteFile(p, []byte(`{"mediaType":"x"}`), 0o644); err != nil {
					b.t.Fatal(err)
				}
				return dir
			},
			want:    2,
			wantErr: "does not match its digest",
		},
		{
			name: "unknown media type is a read error",
			build: func(b *layoutBuilder) string {
				return b.top(b.blob("application/vnd.example+json", map[string]any{}))
			},
			want:    2,
			wantErr: "media type",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := tc.build(newLayout(t))
			args := []string{"-layout", dir}
			if tc.opts.Platforms != nil {
				args = append(args, "-platforms", strings.Join(tc.opts.Platforms, ","))
			}
			for k, v := range tc.opts.Labels {
				args = append(args, "-label", k+"="+v)
			}
			if tc.opts.RequireIndex {
				args = append(args, "-require-index")
			}
			var stdout, stderr bytes.Buffer
			got := run(args, &stdout, &stderr)
			if got != tc.want {
				t.Fatalf("exit %d, want %d; stderr: %s", got, tc.want, stderr.String())
			}
			if tc.wantErr != "" && !strings.Contains(stderr.String(), tc.wantErr) {
				t.Fatalf("stderr %q does not contain %q", stderr.String(), tc.wantErr)
			}
			if got == 0 {
				var top index
				raw, err := os.ReadFile(filepath.Join(dir, "index.json"))
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(raw, &top); err != nil {
					t.Fatal(err)
				}
				if strings.TrimSpace(stdout.String()) != top.Manifests[0].Digest {
					t.Fatalf("stdout %q, want the digest %s", stdout.String(), top.Manifests[0].Digest)
				}
			} else if stdout.Len() != 0 {
				t.Fatalf("a refused or unreadable layout printed %q", stdout.String())
			}
		})
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"-layout"}, {"-label", "novalue", "-layout", "x"}, {"-layout", "x", "extra"}} {
		var stdout, stderr bytes.Buffer
		if got := run(args, &stdout, &stderr); got != 2 {
			t.Errorf("run(%q) = %d, want 2", args, got)
		}
	}
}
