package kvadmin

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/queue"
)

func jobSecret(id uuid.UUID, env, cfg string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: jobpod.JobName(id.String()), Namespace: jobpod.Namespace},
		Data:       map[string][]byte{jobpod.KeyEnv: []byte(env), jobpod.KeyConfig: []byte(cfg)},
	}
}

// Spec 6.3 "New Valkey run_id" and the ACL reconcile: the controller reads
// the password from the job Secret plumbline-job-<jobId> that it wrote
// itself: the RENOVATE_REDIS_URL line of env and redisPrefix of config.json.
func TestSecretUsers(t *testing.T) {
	ok, other, noURL, badUser, badPrefix, off := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	pw := strings.Repeat("ab", 32)
	url := func(id uuid.UUID) string {
		return "RENOVATE_REDIS_URL=rediss://" + UserName(id) + ":" + pw + "@depot-kv.plumbline.svc:6379\n"
	}
	cfg := `{"redisPrefix":"plb:coderpunch.cs0123456789ab:","token":"x"}`
	client := fake.NewClientset(
		jobSecret(ok, "LOG_LEVEL=info\n"+url(ok)+"OSV_OFFLINE_DATABASE_URL=x\n", cfg),
		jobSecret(noURL, "LOG_LEVEL=info\n", cfg),
		jobSecret(badUser, url(other), cfg),
		jobSecret(badPrefix, url(badPrefix), `{"redisPrefix":"plb:a*:"}`),
		jobSecret(off, url(off), cfg),
	)
	access := func(j queue.ActiveJob) (string, error) {
		if j.JobID == off {
			return jobconfig.KVOff, nil
		}
		return jobconfig.KVReadOnly, nil
	}
	s := SecretUsers{Kube: client, Access: access}
	ctx := context.Background()

	u, found, err := s.JobUser(ctx, queue.ActiveJob{JobID: ok})
	if err != nil || !found {
		t.Fatalf("JobUser: %v %v", found, err)
	}
	if u != (JobUser{DomainID: "coderpunch.cs0123456789ab", Access: jobconfig.KVReadOnly, Password: pw}) {
		t.Errorf("JobUser = %+v", u)
	}
	for name, id := range map[string]uuid.UUID{"no Secret": other, "no RENOVATE_REDIS_URL": noURL, "access off": off} {
		if _, found, err := s.JobUser(ctx, queue.ActiveJob{JobID: id}); found || err != nil {
			t.Errorf("%s: found %v, error %v", name, found, err)
		}
	}
	for name, id := range map[string]uuid.UUID{"other user": badUser, "bad redisPrefix": badPrefix} {
		_, found, err := s.JobUser(ctx, queue.ActiveJob{JobID: id})
		if found || err == nil {
			t.Errorf("%s: found %v, error %v", name, found, err)
		} else if strings.Contains(err.Error(), pw) {
			t.Errorf("%s: the error holds the password", name)
		}
	}
	s.Access = func(queue.ActiveJob) (string, error) { return "", errors.New("unknown pool") }
	if _, _, err := s.JobUser(ctx, queue.ActiveJob{JobID: ok}); err == nil {
		t.Error("an access error is lost")
	}
}
