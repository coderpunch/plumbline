// Command imagecheck is the release guard of Plumbline (Spec 5.3.6, Spec 13.1.2,
// ADR-035, test DT-01). The release workflow runs it on the OCI image layout
// that docker buildx wrote, before .github/scripts/publish-image.sh pushes that
// same layout. It refuses each image that has the label
// plumbline.h3x.cat/stub: the stub job image of the tests is never pushed to a
// registry. It can also require labels and an exact platform set, so the pushed
// artifact is the one that was checked.
//
// Usage:
//
//	imagecheck -layout DIR [-platforms linux/amd64,linux/arm64] [-label key=value ...] [-require-index]
//
// On success it prints the digest of the single entry of index.json on stdout,
// the digest that crane push gives for the same layout. Exit codes: 0 accepted,
// 1 refused, 2 usage error or a layout that cannot be read.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// StubLabel marks the stub job image (Spec 13.1.2, D-1).
const StubLabel = "plumbline.h3x.cat/stub"

const (
	mediaOCIIndex      = "application/vnd.oci.image.index.v1+json"
	mediaDockerList    = "application/vnd.docker.distribution.manifest.list.v2+json"
	mediaOCIManifest   = "application/vnd.oci.image.manifest.v1+json"
	mediaDockerV2      = "application/vnd.docker.distribution.manifest.v2+json"
	annotationRefType  = "vnd.docker.reference.type"
	attestationRefType = "attestation-manifest"
	// maxBlob bounds a manifest or configuration read; image configurations
	// are small JSON files.
	maxBlob = 16 << 20
)

// errRefused marks a check failure (exit 1), as opposed to a read error (exit 2).
var errRefused = errors.New("refused")

var digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

type descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Platform    *platform         `json:"platform,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type platform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Variant      string `json:"variant,omitempty"`
}

func (p platform) String() string {
	s := p.OS + "/" + p.Architecture
	if p.Variant != "" {
		s += "/" + p.Variant
	}
	return s
}

type index struct {
	MediaType string       `json:"mediaType"`
	Manifests []descriptor `json:"manifests"`
}

type manifest struct {
	MediaType string     `json:"mediaType"`
	Config    descriptor `json:"config"`
}

type imageConfig struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Variant      string `json:"variant,omitempty"`
	Config       struct {
		Labels map[string]string `json:"Labels"`
	} `json:"config"`
}

// image is one platform image of the layout.
type image struct {
	Digest   string
	Platform string
	Labels   map[string]string
}

// Options are the requirements of one check.
type Options struct {
	// Platforms, if set, is the exact set of platforms of the images.
	Platforms []string
	// Labels must be present with these values in each image.
	Labels map[string]string
	// RequireIndex refuses a layout whose single entry is not an image
	// index. The job images are pinned by an index digest, and the
	// controller reads the OCI index, the linux/amd64 manifest and the image
	// configuration (Spec 5.3.2 step 1, Spec 9.2, Spec 10.9.1, Spec 12.10).
	RequireIndex bool
}

// Check reads the OCI layout in dir and applies the stub rule and opts. It
// returns the digest of the single entry of index.json.
func Check(dir string, opts Options) (string, error) {
	var top index
	raw, err := readFile(filepath.Join(dir, "index.json"))
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return "", fmt.Errorf("index.json: %w", err)
	}
	// Design choice: exactly one entry, as crane push of a layout without
	// --index needs; the checked digest is then the pushed digest.
	if len(top.Manifests) != 1 {
		return "", fmt.Errorf("index.json has %d entries, want 1", len(top.Manifests))
	}
	images, err := walk(dir, top.Manifests[0], 0)
	if err != nil {
		return "", err
	}
	if len(images) == 0 {
		return "", fmt.Errorf("the layout has no image")
	}
	var problems []string
	if mt := top.Manifests[0].MediaType; opts.RequireIndex && mt != mediaOCIIndex && mt != mediaDockerList {
		problems = append(problems, fmt.Sprintf(
			"the entry %s of index.json has the media type %q: it is not an image index, and the image must be pinned by an index digest (Spec 5.3.2)",
			top.Manifests[0].Digest, mt))
	}
	for _, img := range images {
		// Spec 5.3.6: the release workflow refuses to push an image with the
		// label plumbline.h3x.cat/stub="true". Design choice: any value of the
		// label is refused, so a typo such as "True" cannot pass.
		if v, ok := img.Labels[StubLabel]; ok {
			problems = append(problems, fmt.Sprintf(
				"image %s (%s) has the label %s=%q: the stub job image is never pushed (Spec 5.3.6, Spec 13.1.2, ADR-035)",
				img.Digest, img.Platform, StubLabel, v))
		}
		keys := make([]string, 0, len(opts.Labels))
		for k := range opts.Labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if got, ok := img.Labels[k]; !ok || got != opts.Labels[k] {
				problems = append(problems, fmt.Sprintf("image %s (%s): label %s is %q, want %q",
					img.Digest, img.Platform, k, got, opts.Labels[k]))
			}
		}
	}
	if opts.Platforms != nil {
		var got []string
		for _, img := range images {
			got = append(got, img.Platform)
		}
		sort.Strings(got)
		want := slices.Clone(opts.Platforms)
		sort.Strings(want)
		if !slices.Equal(got, want) {
			problems = append(problems, fmt.Sprintf("platforms are %s, want %s",
				strings.Join(got, ","), strings.Join(want, ",")))
		}
	}
	if len(problems) > 0 {
		return "", fmt.Errorf("%w:\n  %s", errRefused, strings.Join(problems, "\n  "))
	}
	return top.Manifests[0].Digest, nil
}

// walk returns the platform images under d. Attestation manifests of buildx
// are not platform images; their configuration is still checked for the stub
// label, so nothing in the layout escapes the rule.
func walk(dir string, d descriptor, depth int) ([]image, error) {
	if depth > 4 {
		return nil, fmt.Errorf("index nesting deeper than 4")
	}
	raw, err := readBlob(dir, d)
	if err != nil {
		return nil, err
	}
	switch d.MediaType {
	case mediaOCIIndex, mediaDockerList:
		var idx index
		if err := json.Unmarshal(raw, &idx); err != nil {
			return nil, fmt.Errorf("index %s: %w", d.Digest, err)
		}
		var out []image
		for _, child := range idx.Manifests {
			imgs, err := walk(dir, child, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, imgs...)
		}
		return out, nil
	case mediaOCIManifest, mediaDockerV2:
		var m manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("manifest %s: %w", d.Digest, err)
		}
		craw, err := readBlob(dir, m.Config)
		if err != nil {
			return nil, err
		}
		var cfg imageConfig
		if err := json.Unmarshal(craw, &cfg); err != nil {
			return nil, fmt.Errorf("config %s: %w", m.Config.Digest, err)
		}
		if d.Annotations[annotationRefType] == attestationRefType {
			if v, ok := cfg.Config.Labels[StubLabel]; ok {
				return nil, fmt.Errorf("%w: attestation manifest %s has the label %s=%q", errRefused, d.Digest, StubLabel, v)
			}
			return nil, nil
		}
		p := platform{OS: cfg.OS, Architecture: cfg.Architecture, Variant: cfg.Variant}
		return []image{{Digest: d.Digest, Platform: p.String(), Labels: cfg.Config.Labels}}, nil
	default:
		return nil, fmt.Errorf("descriptor %s has the media type %q", d.Digest, d.MediaType)
	}
}

// readBlob reads the blob of d and verifies its digest and size.
func readBlob(dir string, d descriptor) ([]byte, error) {
	if !digestRE.MatchString(d.Digest) {
		return nil, fmt.Errorf("digest %q is not a sha256 digest", d.Digest)
	}
	raw, err := readFile(filepath.Join(dir, "blobs", "sha256", strings.TrimPrefix(d.Digest, "sha256:")))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	if "sha256:"+hex.EncodeToString(sum[:]) != d.Digest {
		return nil, fmt.Errorf("blob %s does not match its digest", d.Digest)
	}
	if d.Size != int64(len(raw)) {
		return nil, fmt.Errorf("blob %s has %d bytes, the descriptor says %d", d.Digest, len(raw), d.Size)
	}
	return raw, nil
}

func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxBlob+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxBlob {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxBlob)
	}
	return raw, nil
}

type labelFlags map[string]string

func (l labelFlags) String() string { return fmt.Sprint(map[string]string(l)) }

func (l labelFlags) Set(s string) error {
	k, v, ok := strings.Cut(s, "=")
	if !ok || k == "" {
		return fmt.Errorf("label %q is not key=value", s)
	}
	l[k] = v
	return nil
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("imagecheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	layout := fs.String("layout", "", "OCI image layout directory (required)")
	platforms := fs.String("platforms", "", "exact comma-separated platform set, for example linux/amd64,linux/arm64")
	labels := labelFlags{}
	fs.Var(labels, "label", "required label key=value (repeatable)")
	requireIndex := fs.Bool("require-index", false, "refuse a layout whose entry is not an image index")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *layout == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: imagecheck -layout DIR [-platforms LIST] [-label key=value ...] [-require-index]")
		return 2
	}
	opts := Options{Labels: labels, RequireIndex: *requireIndex}
	if *platforms != "" {
		opts.Platforms = strings.Split(*platforms, ",")
	}
	digest, err := Check(*layout, opts)
	if errors.Is(err, errRefused) {
		fmt.Fprintf(stderr, "imagecheck: %s: %v\n", *layout, err)
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "imagecheck: %s: %v\n", *layout, err)
		return 2
	}
	fmt.Fprintln(stdout, digest)
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
