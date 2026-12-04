package model

// Ranges of the scalar columns of job_result (Spec 7.6). The ingest of the
// api role checks them before it writes the row; the controller checks them
// again when it reads the row, because the api role is the untrusted side of
// TB-5 (Spec 11.5.5 TM-22). Both sides use these constants, so the ranges
// cannot drift apart. The lower bound of each range is 0.
const (
	// MaxDurationMS bounds job_result.duration_ms (durationMs of the line
	// Repository finished): one day.
	MaxDurationMS = 86_400_000
	// MaxContentCreated bounds job_result.content_created.
	MaxContentCreated = 10_000_000
	// MaxExitCode bounds job_result.exit_code_reported (JobStats.exitCode).
	MaxExitCode = 255
)
