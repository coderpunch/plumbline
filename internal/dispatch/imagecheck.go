package dispatch

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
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
