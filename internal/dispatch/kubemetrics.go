package dispatch

import (
	"errors"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/coderpunch/plumbline/internal/metrics"
)

// Kubernetes verbs and resources of plumbline_kube_requests_total (Spec 10.4.5).
const (
	KubeVerbCreate = "create"
	KubeVerbGet    = "get"
	KubeVerbList   = "list"
	KubeVerbPatch  = "patch"
	KubeVerbDelete = "delete"
)

// CountKubeRequest counts one Kubernetes API call of the controller in
// plumbline_kube_requests_total{verb,resource,code} (Spec 10.4.5: "Kubernetes
// API calls of the controller"). code is the HTTP status: 201 for a good
// create, 200 for another good call, the status of an API error, or
// "error" for an error without a status (a timeout or a cut connection).
// The lifecycle controller, the configuration check runner and the probe of
// the gate kube-api use it, so each call of the controller counts once.
func CountKubeRequest(m *metrics.Controller, verb, resource string, err error) {
	if m == nil {
		return
	}
	code := "200"
	if verb == KubeVerbCreate {
		code = "201"
	}
	if err != nil {
		code = "error"
		var st apierrors.APIStatus
		if errors.As(err, &st) && st.Status().Code != 0 {
			code = strconv.Itoa(int(st.Status().Code))
		}
	}
	m.KubeRequests.WithLabelValues(verb, resource, code).Inc()
}
