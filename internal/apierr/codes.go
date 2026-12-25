package apierr

import "net/http"

// Code is a machine code of the field plumblineCode (Spec 7.2, "Errors").
type Code string

// The machine codes of the table of Spec 7.2, in the order of the table.
const (
	CodeAPIDisabled           Code = "api-disabled"
	CodeBodyTooLarge          Code = "body-too-large"
	CodeInvalidBody           Code = "invalid-body"
	CodeInvalidLimit          Code = "invalid-limit"
	CodeInvalidCursor         Code = "invalid-cursor"
	CodeInvalidParameter      Code = "invalid-parameter"
	CodeInvalidOrgRepo        Code = "invalid-org-repo"
	CodeRepoNotInstalled      Code = "repo-not-installed"
	CodeInstallationSuspended Code = "installation-suspended"
	CodeOrgNotFound           Code = "org-not-found"
	CodeRBACUnavailable       Code = "rbac-unavailable"
	CodeQueueNotFound         Code = "queue-not-found"
	CodeReservedQueueName     Code = "reserved-queue-name"
	CodeQueueExists           Code = "queue-exists"
	CodeQueueLocked           Code = "queue-locked"
	CodeQueueAssigned         Code = "queue-assigned"
	CodeQueueInUse            Code = "queue-in-use"
	CodeDeclaredInConfig      Code = "declared-in-config"
	CodeExecPoolQueue         Code = "exec-pool-queue"
	CodeRepoCacheNotFound     Code = "repo-cache-not-found"
	CodeDomainNotFound        Code = "domain-not-found"
	// CodeDepotDisabled: the depot part of an extension operation is off
	// (Spec 7.2, Spec 7.4; design choice M2 Q-10).
	CodeDepotDisabled         Code = "depot-disabled"
	CodeAttemptNotActive      Code = "attempt-not-active"
	CodeJobCancelled          Code = "job-cancelled"
	CodeUploadInProgress      Code = "upload-in-progress"
	CodeContentSHA256Mismatch Code = "content-sha256-mismatch"
	CodeUploadTooLarge        Code = "upload-too-large"
	CodeUnsupportedEncoding   Code = "unsupported-encoding"
	CodeAPIKeyNotFound        Code = "api-key-not-found"
	CodeDepotPartial          Code = "depot-partial"
	CodeJobNotFound           Code = "job-not-found"
	CodeLogNotFound           Code = "log-not-found"
	CodeLogExpired            Code = "log-expired"
	CodeLatestNeedsRepository Code = "latest-needs-repository"
	CodeJobFinished           Code = "job-finished"
	// CodeTooManyStreams: the replica serves the maximum number of live
	// log streams (Spec 7.2, Spec 7.4, ADR-038; M4 Q-51).
	CodeTooManyStreams Code = "too-many-streams"
	CodeInternal       Code = "internal"
)

// codeStatus is the status column of the table of Spec 7.2. The status of
// rbac-unavailable depends on the mode (Status).
var codeStatus = map[Code]int{
	CodeAPIDisabled:           http.StatusNotFound,
	CodeBodyTooLarge:          http.StatusBadRequest,
	CodeInvalidBody:           http.StatusBadRequest,
	CodeInvalidLimit:          http.StatusBadRequest,
	CodeInvalidCursor:         http.StatusBadRequest,
	CodeInvalidParameter:      http.StatusBadRequest,
	CodeInvalidOrgRepo:        http.StatusBadRequest,
	CodeRepoNotInstalled:      http.StatusNotFound,
	CodeInstallationSuspended: http.StatusNotFound,
	CodeOrgNotFound:           http.StatusNotFound,
	CodeRBACUnavailable:       http.StatusServiceUnavailable,
	CodeQueueNotFound:         http.StatusNotFound,
	CodeReservedQueueName:     http.StatusBadRequest,
	CodeQueueExists:           http.StatusConflict,
	CodeQueueLocked:           http.StatusConflict,
	CodeQueueAssigned:         http.StatusConflict,
	CodeQueueInUse:            http.StatusConflict,
	CodeDeclaredInConfig:      http.StatusConflict,
	CodeExecPoolQueue:         http.StatusConflict,
	CodeRepoCacheNotFound:     http.StatusNotFound,
	CodeDomainNotFound:        http.StatusNotFound,
	CodeDepotDisabled:         http.StatusNotFound,
	CodeAttemptNotActive:      http.StatusConflict,
	CodeJobCancelled:          http.StatusConflict,
	CodeUploadInProgress:      http.StatusConflict,
	CodeContentSHA256Mismatch: http.StatusUnprocessableEntity,
	CodeUploadTooLarge:        http.StatusRequestEntityTooLarge,
	CodeUnsupportedEncoding:   http.StatusUnsupportedMediaType,
	CodeAPIKeyNotFound:        http.StatusNotFound,
	CodeDepotPartial:          http.StatusBadGateway,
	CodeJobNotFound:           http.StatusNotFound,
	CodeLogNotFound:           http.StatusNotFound,
	CodeLogExpired:            http.StatusNotFound,
	CodeLatestNeedsRepository: http.StatusBadRequest,
	CodeJobFinished:           http.StatusConflict,
	CodeTooManyStreams:        http.StatusServiceUnavailable,
	CodeInternal:              http.StatusInternalServerError,
}

// Codes lists every machine code of Spec 7.2.
var Codes = []Code{
	CodeAPIDisabled, CodeBodyTooLarge, CodeInvalidBody, CodeInvalidLimit, CodeInvalidCursor,
	CodeInvalidParameter, CodeInvalidOrgRepo, CodeRepoNotInstalled, CodeInstallationSuspended,
	CodeOrgNotFound, CodeRBACUnavailable, CodeQueueNotFound, CodeReservedQueueName, CodeQueueExists,
	CodeQueueLocked, CodeQueueAssigned, CodeQueueInUse, CodeDeclaredInConfig, CodeExecPoolQueue,
	CodeRepoCacheNotFound, CodeDomainNotFound, CodeDepotDisabled, CodeAttemptNotActive, CodeJobCancelled,
	CodeUploadInProgress, CodeContentSHA256Mismatch, CodeUploadTooLarge, CodeUnsupportedEncoding,
	CodeAPIKeyNotFound, CodeDepotPartial, CodeJobNotFound, CodeLogNotFound, CodeLogExpired,
	CodeLatestNeedsRepository, CodeJobFinished, CodeTooManyStreams, CodeInternal,
}

// Valid reports whether c is a code of Spec 7.2.
func (c Code) Valid() bool { _, ok := codeStatus[c]; return ok }

// Status returns the HTTP status of the code in mode (Spec 7.2): the table
// value; rbac-unavailable is 503 in strict mode and 500 in ee mode
// (ADR-034). An unknown code gives 500.
func (c Code) Status(mode Mode) int {
	if c == CodeRBACUnavailable && mode == ModeEE {
		return http.StatusInternalServerError
	}
	if s, ok := codeStatus[c]; ok {
		return s
	}
	return http.StatusInternalServerError
}
