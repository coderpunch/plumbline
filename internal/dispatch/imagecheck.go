package dispatch

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The labels of a job image that the image check reads (Spec 5.3.2 step 2).
const (
	LabelJobProtocol     = "plumbline.h3x.cat/job-protocol"
	LabelRenovateVersion = "plumbline.h3x.cat/renovate-version"
)

// JobProtocol is the job protocol of this release: "Version 1 is the
// contract of this part" (Spec 5.3.2).
const JobProtocol = "1"

// SupportedCLIMajors are the major CLI versions that this release supports
// (Spec 5.3.2 step 3).
//
// Design choice: the release notes name the supported majors; this release
// pins 45.3.2 (Spec 5.3.1), so it supports major 45.
var SupportedCLIMajors = []int{45}

// fullSuffix is the tag suffix of the full image variant (Spec 5.3.1, EE-071).
const fullSuffix = "-full"

// CheckImage applies the three conditions of step 3 of Spec 5.3.2 to the
// reference of a pool image (pools[].image) and the labels of its image
// configuration (step 2). nil means the pool is usable; an error means the
// controller marks the pool image-refused (step 4). The registry read of
// step 1 and the cache by digest of step 5 are the caller's.
//
// Design choice: the tag of the full variant is "<version>-full" (Spec
// 5.3.1), so the suffix is not part of the compare with the label.
func CheckImage(ref string, labels map[string]string) error {
	if p := labels[LabelJobProtocol]; p != JobProtocol {
		return fmt.Errorf("image %s: label %s is %q, want %q (Spec 5.3.2)", ref, LabelJobProtocol, p, JobProtocol)
	}
	version := labels[LabelRenovateVersion]
	major, err := cliMajor(version)
	if err != nil {
		return fmt.Errorf("image %s: label %s: %w", ref, LabelRenovateVersion, err)
	}
	if !slices.Contains(SupportedCLIMajors, major) {
		return fmt.Errorf("image %s: CLI major version %d is not supported by this release (supported: %v, Spec 5.3.2)", ref, major, SupportedCLIMajors)
	}
	tag := strings.TrimSuffix(imageTag(ref), fullSuffix)
	if tag != version {
		return fmt.Errorf("image %s: the tag %q does not equal the label %s %q (Spec 5.3.2)", ref, tag, LabelRenovateVersion, version)
	}
	return nil
}

// imageTag returns the tag of "<name>:<tag>[@<digest>]", or "".
func imageTag(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	i := strings.LastIndex(ref, ":")
	if i < 0 || strings.Contains(ref[i:], "/") {
		return ""
	}
	return ref[i+1:]
}

// cliMajor returns the major of a version "<major>.<minor>.<patch>".
func cliMajor(v string) (int, error) {
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return 0, fmt.Errorf("%q is not a version major.minor.patch", v)
	}
	var major int
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || p != strconv.Itoa(n) {
			return 0, fmt.Errorf("%q is not a version major.minor.patch", v)
		}
		if i == 0 {
			major = n
		}
	}
	return major, nil
}

// ImageState is the column pool_state.image_state (Spec 3.2.14): the
// result of the image check of Spec 5.3.2 for the image of a pool.
type ImageState string

// The values of pool_state.image_state (Spec 3.2.14).
const (
	ImagePending ImageState = "pending"       // before the image check
	ImageUsable  ImageState = "usable"        // the image passed step 3
	ImageRefused ImageState = "image-refused" // step 4
)

// ImageResult is the result of the image check of one pool (Spec 5.3.2
// step 6): the image reference that was checked, the CLI version label of
// the image ("" if the check did not read it) and the state.
type ImageResult struct {
	Image           string
	RenovateVersion string
	State           ImageState
}

// ImageResults is the optional part of an Images implementation that gives
// the result of the image check of each pool, for the pool_state row of
// Spec 5.3.2 step 6. ok is false while the check of the pool has no result.
type ImageResults interface {
	ImageResult(pool string) (ImageResult, bool)
}

// writeImageStateSQL writes the result of the image check into the
// pool_state row of the pool (Spec 5.3.2 step 6, Spec 3.2.14). A pool
// without a row gets one with the checksum "": the controller writes the
// current checksum at its start (Spec 5.16.3), and the column is NOT NULL.
const writeImageStateSQL = `INSERT INTO plumbline.pool_state (pool, config_checksum, image, renovate_version, image_state)
VALUES ($1, '', $2, $3, $4)
ON CONFLICT (pool) DO UPDATE
   SET image = EXCLUDED.image, renovate_version = EXCLUDED.renovate_version,
       image_state = EXCLUDED.image_state, updated_at = now()`

// WriteImageState writes the image result r of pool into its pool_state
// row in tx (Spec 5.3.2 step 6). The controller leader calls it in a fenced
// transaction (Spec 3.4.3), at each image check, for a pool of the
// configuration only. renovate_version is NULL when r has no version.
func WriteImageState(ctx context.Context, tx pgx.Tx, pool string, r ImageResult) error {
	var version *string
	if r.RenovateVersion != "" {
		version = &r.RenovateVersion
	}
	state := r.State
	if state == "" {
		state = ImagePending
	}
	_, err := tx.Exec(ctx, writeImageStateSQL, pool, r.Image, version, string(state))
	return err
}
