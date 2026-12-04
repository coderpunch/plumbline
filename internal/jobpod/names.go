// Package jobpod builds the Kubernetes objects of a Plumbline job and of a
// configuration check (Spec 5.2, Spec 5.6, Spec 5.16.4), and classifies the
// end of a job attempt (Spec 5.9). All functions are pure: no package here
// calls the Kubernetes API.
package jobpod

import (
	"fmt"
	"regexp"
	"strconv"
)

// Namespace is the namespace of every job and check object (Spec 5.2.1, ADR-019).
const Namespace = "plumbline-jobs"

// Label and annotation keys (Spec 5.2.1). The prefix plumbline.h3x.cat/ is
// the placeholder of Q13.
const (
	LabelName    = "app.kubernetes.io/name"
	LabelKind    = "plumbline.h3x.cat/kind"
	LabelJob     = "plumbline.h3x.cat/job"
	LabelTenant  = "plumbline.h3x.cat/tenant"
	LabelPool    = "plumbline.h3x.cat/pool"
	LabelClass   = "plumbline.h3x.cat/class"
	LabelEgress  = "plumbline.h3x.cat/egress"
	AnnotRepo    = "plumbline.h3x.cat/repository"
	AnnotAttempt = "plumbline.h3x.cat/attempt"
	AnnotEpoch   = "plumbline.h3x.cat/epoch"
)

// Label values (Spec 5.2.1, Spec 5.16.4).
const (
	NameValue    = "plumbline-job" // value of LabelName for every job and check object
	KindJob      = "job"
	KindValidate = "validate"
)

// Fixed Pod values (Spec 5.2.2).
const (
	RuntimeClass      = "kata-ci"
	ServiceAccount    = "plumbline-job"
	PriorityClass     = "plumbline-job"
	ContainerName     = "renovate" // the container whose exit code the classifier reads (Spec 5.9.1)
	InitContainerName = "prepare"
	JobDir            = "/plumbline/job"

	volumeTmp           = "tmp"
	volumeContainerbase = "containerbase"
	volumeJob           = "job"
	pathTmp             = "/tmp"
	pathContainerbase   = "/opt/containerbase"
	envJobDir           = "PLUMBLINE_JOB_DIR"
	envMode             = "PLUMBLINE_MODE"
	modeValidate        = "validate"
	secretFileMode      = int32(0o444) // 292 in the API object (Spec 5.8.1 notes)
)

var (
	// Spec 5.2.1: <jobId> must match this pattern.
	jobIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
	// Spec 5.16.2: the pool checksum is a lower-case hex SHA-256.
	checksumRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// The image rule of the admission policy (Spec 5.8.1, variables jobImage
	// and fullImage). The policy allows the full image only for the pools in
	// its list; the configuration load checks the pool side (Spec 5.3.1).
	jobImageRe  = regexp.MustCompile(`^ghcr\.io/coderpunch/plumbline-job:[0-9]+\.[0-9]+\.[0-9]+@sha256:[0-9a-f]{64}$`)
	fullImageRe = regexp.MustCompile(`^ghcr\.io/coderpunch/plumbline-job:[0-9]+\.[0-9]+\.[0-9]+-full@sha256:[0-9a-f]{64}$`)
)

// JobName is the name of the Pod and of the Secret of job jobID (Spec 5.2.1).
func JobName(jobID string) string { return "plumbline-job-" + jobID }

// CheckName is the name of the check Pod and of its Secret for a pool
// checksum: the first 16 hex characters of the checksum (Spec 5.16.4).
func CheckName(checksum string) (string, error) {
	if !checksumRe.MatchString(checksum) {
		return "", fmt.Errorf("jobpod: the pool checksum must be 64 lower-case hex characters (Spec 5.16.2)")
	}
	return "plumbline-validate-" + checksum[:16], nil
}

func validJobID(id string) error {
	if !jobIDRe.MatchString(id) {
		return fmt.Errorf("jobpod: job ID %q does not match %s (Spec 5.2.1)", id, jobIDRe)
	}
	return nil
}

func validImage(image string) error {
	if !jobImageRe.MatchString(image) && !fullImageRe.MatchString(image) {
		return fmt.Errorf("jobpod: image %q is not a pinned plumbline-job image (Spec 5.8.1)", image)
	}
	return nil
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }
