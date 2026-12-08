package kvadmin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/queue"
)

// envRedisURL is the env line of the Valkey user (Spec 6.8).
const envRedisURL = "RENOVATE_REDIS_URL="

// SecretUsers is the JobUsers of the job Secrets (Spec 6.3): it reads the
// Secret plumbline-job-<jobId> in the job namespace. The controller has get
// on Secrets in plumbline-jobs (ADR-013).
//
//   - The password and the user come from the RENOVATE_REDIS_URL line of the
//     key env. The user must be plb-job-<jobId>.
//   - The domain comes from redisPrefix plb:<domainId>: of the key
//     config.json (Spec 6.3 rule I1).
//   - The access comes from Access, the rules of Spec 6.3 "Read-only rules"
//     (jobconfig.Builder.KVAccess for the pool, the tenant and the
//     repository of the job). Design choice: the Secret does not hold the
//     access, and the rules give the same answer for the same configuration.
type SecretUsers struct {
	Kube kubernetes.Interface
	// Namespace: "" gives jobpod.Namespace (plumbline-jobs).
	Namespace string
	// Access returns jobconfig.KVReadWrite, KVReadOnly or KVOff for a job.
	Access func(job queue.ActiveJob) (string, error)
}

// JobUser implements JobUsers. It never puts the password into an error.
func (s SecretUsers) JobUser(ctx context.Context, job queue.ActiveJob) (JobUser, bool, error) {
	ns := s.Namespace
	if ns == "" {
		ns = jobpod.Namespace
	}
	sec, err := s.Kube.CoreV1().Secrets(ns).Get(ctx, jobpod.JobName(job.JobID.String()), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return JobUser{}, false, nil
	}
	if err != nil {
		return JobUser{}, false, fmt.Errorf("kvadmin: reading the job Secret: %w", err)
	}
	return userFromSecret(job, sec.Data, s.Access)
}

func userFromSecret(job queue.ActiveJob, data map[string][]byte, access func(queue.ActiveJob) (string, error)) (JobUser, bool, error) {
	var raw string
	for line := range strings.SplitSeq(string(data[jobpod.KeyEnv]), "\n") {
		if v, ok := strings.CutPrefix(line, envRedisURL); ok {
			raw = v
			break
		}
	}
	if raw == "" {
		return JobUser{}, false, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		// The url error would repeat the value with the password.
		return JobUser{}, false, fmt.Errorf("kvadmin: the RENOVATE_REDIS_URL line of job %s is not a URL with a user", job.JobID)
	}
	pw, ok := u.User.Password()
	if !ok || pw == "" || u.User.Username() != UserName(job.JobID) {
		return JobUser{}, false, fmt.Errorf("kvadmin: the RENOVATE_REDIS_URL line of job %s has not the user %s with a password", job.JobID, UserName(job.JobID))
	}
	var cfg struct {
		RedisPrefix string `json:"redisPrefix"`
	}
	if err := json.Unmarshal(data[jobpod.KeyConfig], &cfg); err != nil {
		return JobUser{}, false, fmt.Errorf("kvadmin: config.json of job %s: %w", job.JobID, err)
	}
	domain, ok := strings.CutPrefix(cfg.RedisPrefix, "plb:")
	domain, ok2 := strings.CutSuffix(domain, ":")
	if !ok || !ok2 || !jobconfig.ValidDomainID(domain) {
		return JobUser{}, false, fmt.Errorf("kvadmin: config.json of job %s has no redisPrefix plb:<domainId>:", job.JobID)
	}
	a, err := access(job)
	if err != nil {
		return JobUser{}, false, fmt.Errorf("kvadmin: depot-kv access of job %s: %w", job.JobID, err)
	}
	if a != jobconfig.KVReadWrite && a != jobconfig.KVReadOnly {
		return JobUser{}, false, nil
	}
	return JobUser{DomainID: domain, Access: a, Password: pw}, true, nil
}
