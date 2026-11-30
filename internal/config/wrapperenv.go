package config

import "regexp"

// WrapperExportPattern is the I-01 allowlist of the names that the wrapper
// of the job image exports (Spec 5.3.3, Spec 5.3.4). It equals EXPORT_RE of
// the wrapper script images/job/plumbline-job.sh; a test of
// internal/jobconfig compares the two.
const WrapperExportPattern = `^(LOG_LEVEL|LOG_FORMAT|LOG_FILE|LOG_FILE_LEVEL|LOG_CONTEXT|RENOVATE_CONFIG_FILE|RENOVATE_REDIS_URL|RENOVATE_X_[A-Z0-9_]+|URL_REPLACE_[0-9]+_(FROM|TO)|OSV_OFFLINE_[A-Z0-9_]+|NODE_OPTIONS|RENOVATE_NODE_OPTIONS|RENOVATE_NODE_ARGS|PIP_INDEX_URL|HTTP_PROXY|HTTPS_PROXY|NO_PROXY)$`

// WrapperSettingPattern is the list of the PLUMBLINE_* names that the
// wrapper keeps as its own settings (Spec 5.2.5, Spec 5.3.4). It equals
// SETTING_RE of the wrapper script.
const WrapperSettingPattern = `^PLUMBLINE_(JOB_ID|REPO_CACHE_FILE|REPORT_FILE|LOG_MAX_BYTES|REPORT_MAX_BYTES|CACHE_MAX_BYTES|CACHE_RESTORE_TIMEOUT|CACHE_UPLOAD_ATTEMPTS|DISK_WARN_THRESHOLD|DISK_FILTERS)$`

var (
	wrapperExportRe  = regexp.MustCompile(WrapperExportPattern)
	wrapperSettingRe = regexp.MustCompile(WrapperSettingPattern)
)

// IsWrapperEnvName reports whether a line of the env key of the job Secret
// may have the name: an exported name or a wrapper setting. The wrapper
// stops a job with exit code 80 for any other name (Spec 5.3.3).
//
// Design choice: the one source of the wrapper allowlist for the job
// configuration builder (internal/jobconfig) and the Secret checks
// (internal/jobpod).
func IsWrapperEnvName(name string) bool {
	return wrapperExportRe.MatchString(name) || wrapperSettingRe.MatchString(name)
}
