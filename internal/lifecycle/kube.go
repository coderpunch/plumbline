package lifecycle

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobpod"
)

// PodLogs is the LogSource of the Kubernetes API: GET pods/log of the
// container renovate with follow=true and timestamps=true (Spec 5.11.1).
type PodLogs struct {
	Client kubernetes.Interface
}

// logWindow is the part of one log stream that the API server sends before
// the capture reads it (Spec 5.11.1 "Memory"). The window of net/http is 4 MiB.
const logWindow = 256 << 10

// NewPodLogs returns a PodLogs whose client has the receive window logWindow
// for each stream. The other clients of rc keep their window.
func NewPodLogs(rc *rest.Config) (PodLogs, error) {
	rc = rest.CopyConfig(rc)
	// The clients of equal configurations share one transport of client-go.
	// A configuration with a dial function has its own.
	rc.Dial = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	hc, err := rest.HTTPClientFor(rc)
	if err != nil {
		return PodLogs{}, err
	}
	rt := hc.Transport
	for {
		w, ok := rt.(utilnet.RoundTripperWrapper)
		if !ok {
			break
		}
		rt = w.WrappedRoundTripper()
	}
	tr, ok := rt.(*http.Transport)
	if !ok {
		return PodLogs{}, fmt.Errorf("lifecycle: the client of the Pod logs has the transport %T, not *http.Transport", rt)
	}
	tr.HTTP2 = &http.HTTP2Config{MaxReceiveBufferPerStream: logWindow}
	client, err := kubernetes.NewForConfigAndClient(rc, hc)
	if err != nil {
		return PodLogs{}, err
	}
	return PodLogs{Client: client}, nil
}

// Follow implements LogSource.
func (p PodLogs) Follow(ctx context.Context, namespace, pod string, since time.Time) (io.ReadCloser, error) {
	opts := &corev1.PodLogOptions{Container: jobpod.ContainerName, Follow: true, Timestamps: true}
	if !since.IsZero() {
		opts.SinceTime = &metav1.Time{Time: since}
	}
	return p.Client.CoreV1().Pods(namespace).GetLogs(pod, opts).Stream(ctx)
}

// Kubernetes verbs and resources of plumbline_kube_requests_total (Spec 10.4.5).
const (
	verbCreate = dispatch.KubeVerbCreate
	verbGet    = dispatch.KubeVerbGet
	verbList   = dispatch.KubeVerbList
	verbPatch  = dispatch.KubeVerbPatch
	verbDelete = dispatch.KubeVerbDelete
	resPods    = "pods"
	resSecrets = "secrets"
)

// observe counts one call of the Kubernetes API (plumbline_kube_requests_total)
// and reports it to the gate kube-api (Spec 4.9.2). The creates of Start
// do not go to the gate: the dispatcher counts their result itself.
func (c *Controller) observe(verb, resource string, err error, gate bool) {
	dispatch.CountKubeRequest(c.o.Metrics, verb, resource, err)
	if gate {
		c.o.KubeAPI.Observe(err)
	}
}

func (c *Controller) pods() podsAPI { return c.o.Kube.CoreV1().Pods(c.o.Namespace) }

type podsAPI interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.Pod, error)
	Delete(ctx context.Context, name string, opts metav1.DeleteOptions) error
}

// getPod reads a Pod from the API. nil and no error: the Pod is gone.
func (c *Controller) getPod(ctx context.Context, name string) (*corev1.Pod, error) {
	p, err := c.pods().Get(ctx, name, metav1.GetOptions{})
	c.observe(verbGet, resPods, err, true)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	return p, err
}

// deletePod deletes a Pod with the grace period grace (nil: the grace of
// the Pod spec). A Pod that is gone counts as deleted.
func (c *Controller) deletePod(ctx context.Context, name string, grace *int64) error {
	err := c.pods().Delete(ctx, name, metav1.DeleteOptions{GracePeriodSeconds: grace})
	c.observe(verbDelete, resPods, err, true)
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (c *Controller) deleteSecret(ctx context.Context, name string) error {
	err := c.o.Kube.CoreV1().Secrets(c.o.Namespace).Delete(ctx, name, metav1.DeleteOptions{})
	c.observe(verbDelete, resSecrets, err, true)
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// secretGone reports whether the Secret is gone from the API.
func (c *Controller) secretGone(ctx context.Context, name string) (bool, error) {
	_, err := c.o.Kube.CoreV1().Secrets(c.o.Namespace).Get(ctx, name, metav1.GetOptions{})
	c.observe(verbGet, resSecrets, err, true)
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	return false, err
}

// patchOwner sets the ownerReference of the Secret to the Pod (step 7 of
// Spec 5.1.5). It tries 3 times; after that, adoption repairs it.
func (c *Controller) patchOwner(ctx context.Context, pod *corev1.Pod) error {
	patch, err := jobpod.OwnerPatch(pod)
	if err != nil {
		return err
	}
	for i := range 3 {
		_, err = c.o.Kube.CoreV1().Secrets(c.o.Namespace).Patch(ctx, pod.Name, types.MergePatchType, patch, metav1.PatchOptions{})
		c.observe(verbPatch, resSecrets, err, true)
		if err == nil || apierrors.IsNotFound(err) {
			return err
		}
		if i < 2 && !sleep(ctx, 200*time.Millisecond) {
			return ctx.Err()
		}
	}
	return err
}

// hasOwner reports whether the owners of a Secret have its Pod.
func hasOwner(owners []metav1.OwnerReference, pod *corev1.Pod) bool {
	for _, r := range owners {
		if r.Kind == "Pod" && r.Name == pod.Name && (pod.UID == "" || r.UID == pod.UID) {
			return true
		}
	}
	return false
}

// sleep waits d or until ctx ends; it reports false if ctx ended.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// createKind is the case of a failed create of Spec 5.1.5 (ADR-026).
type createKind int

const (
	createQuota    createKind = iota + 1 // 403 exceeded quota: release
	createAPI                            // timeout, connection error, 429, 5xx: release
	createConflict                       // 409: an old object of the job exists
	createDenied                         // each other 403, 422 and other answers: infra-failure
)

// classifyCreate gives the case of a failed create (Spec 5.1.5, ADR-026).
//
// Design choice: a create whose context ended (the term ended: a step-down,
// a rollout) is createAPI, not createDenied. client-go then returns a plain
// context.Canceled, which is no answer of the API server, so it is no
// refusal and no Plumbline bug (Spec 5.1.5, Spec 10.4.5 create-failed), and
// no 409 that starts the delete and wait of create. createFailed and launch
// end such a start as at the lease end (releaseNotLeader, Spec 3.4.2).
func classifyCreate(ctx context.Context, err error, isQuota, isAPI func(error) bool) createKind {
	switch {
	case ctx.Err() != nil:
		return createAPI
	case isQuota(err):
		return createQuota
	case isAPI(err):
		return createAPI
	case apierrors.IsAlreadyExists(err):
		return createConflict
	}
	return createDenied
}
