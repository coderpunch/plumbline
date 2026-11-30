//go:build cluster

package cluster

import (
	"strings"
	"testing"
)

// canI is one `kubectl auth can-i` question: the verb, the resource (with an
// optional /name), the namespace ("" for a cluster scope) and the answer.
type canI struct {
	verb, resource, ns string
	want               bool
}

// subresources are the Pod subresources that the questions name; any other
// <resource>/<x> is a resource name, for example namespaces/plumbline-jobs.
var subresources = map[string]bool{"log": true, "exec": true, "attach": true, "portforward": true, "ephemeralcontainers": true}

// TestST08KubernetesRBAC asks `kubectl auth can-i --as` for each
// ServiceAccount of Spec 11.4.2 (ST-08). Each one must have only the rights
// of that table: the controller has the Role in plumbline-jobs and the
// ClusterRole plumbline-controller-nodes, and nothing else; the other
// ServiceAccounts have no right.
func TestST08KubernetesRBAC(t *testing.T) {
	k := newKube(t)
	sa := func(ns, name string) string { return "system:serviceaccount:" + ns + ":" + name }

	// Spec 11.4.2: the rights of plumbline-controller.
	controller := []canI{
		{"create", "pods", jobNS, true}, {"get", "pods", jobNS, true}, {"list", "pods", jobNS, true},
		{"watch", "pods", jobNS, true}, {"delete", "pods", jobNS, true},
		{"get", "pods/log", jobNS, true},
		{"create", "secrets", jobNS, true}, {"get", "secrets", jobNS, true}, {"list", "secrets", jobNS, true},
		{"watch", "secrets", jobNS, true}, {"delete", "secrets", jobNS, true}, {"patch", "secrets", jobNS, true},
		{"get", "resourcequotas", jobNS, true}, {"list", "resourcequotas", jobNS, true}, {"watch", "resourcequotas", jobNS, true},
		{"get", "nodes", "", true}, {"list", "nodes", "", true}, {"watch", "nodes", "", true},
		{"get", "namespaces/" + jobNS, "", true},
		// Spec 11.4.2: no update or patch of Pods, no update of Secrets,
		// no exec, attach, port-forward or ephemeral containers.
		{"update", "pods", jobNS, false}, {"patch", "pods", jobNS, false},
		{"update", "secrets", jobNS, false}, {"deletecollection", "pods", jobNS, false},
		{"create", "pods/exec", jobNS, false}, {"create", "pods/attach", jobNS, false},
		{"create", "pods/portforward", jobNS, false},
		{"update", "pods/ephemeralcontainers", jobNS, false}, {"patch", "pods/ephemeralcontainers", jobNS, false},
		{"update", "resourcequotas", jobNS, false},
		// No Secret access outside plumbline-jobs, and no right in plumbline and plumbline-system (Spec 12.2.3).
		{"get", "secrets", systemNS, false}, {"list", "secrets", systemNS, false},
		{"get", "secrets", appsNS, false}, {"get", "secrets", "kube-system", false},
		{"get", "configmaps", systemNS, false}, {"get", "pods", systemNS, false},
		{"patch", "deployments.apps", systemNS, false}, {"patch", "deployments.apps", appsNS, false},
		{"get", "configmaps", jobNS, false}, {"create", "networkpolicies.networking.k8s.io", jobNS, false},
		{"create", "pods", "default", false},
		{"update", "nodes", "", false}, {"patch", "nodes", "", false}, {"delete", "nodes", "", false},
		{"get", "namespaces/" + systemNS, "", false}, {"list", "namespaces", "", false},
		{"create", "clusterrolebindings.rbac.authorization.k8s.io", "", false},
		{"create", "rolebindings.rbac.authorization.k8s.io", jobNS, false},
		{"patch", "validatingadmissionpolicies.admissionregistration.k8s.io", "", false},
	}
	// Spec 11.4.2: the other ServiceAccounts have no right.
	none := []canI{
		{"get", "pods", jobNS, false}, {"create", "pods", jobNS, false}, {"get", "secrets", jobNS, false},
		{"get", "secrets", appsNS, false}, {"list", "pods", appsNS, false}, {"get", "configmaps", appsNS, false},
		{"get", "secrets", systemNS, false}, {"get", "nodes", "", false}, {"get", "namespaces/" + jobNS, "", false},
	}
	subjects := []struct {
		as  string
		cks []canI
	}{
		{sa(systemNS, "plumbline-controller"), controller},
		{sa(appsNS, "plumbline-api"), none},
		{sa(appsNS, "plumbline-webhook"), none},
		{sa(appsNS, "depot-kv"), none},
		{sa(appsNS, "depot-http"), none},
		{sa(jobNS, "plumbline-job"), none},
	}
	for _, s := range subjects {
		t.Run(s.as, func(t *testing.T) {
			for _, c := range s.cks {
				// The groups of a real ServiceAccount token, so a binding to a
				// group also counts.
				saNS := strings.Split(s.as, ":")[2]
				args := []string{"auth", "can-i", c.verb}
				// kubectl reads <resource>/<x> as a name; a subresource needs
				// the flag --subresource.
				if res, sub, ok := strings.Cut(c.resource, "/"); ok && subresources[sub] {
					args = append(args, res, "--subresource", sub)
				} else {
					args = append(args, c.resource)
				}
				args = append(args, "--as", s.as,
					"--as-group", "system:serviceaccounts", "--as-group", "system:serviceaccounts:"+saNS,
					"--as-group", "system:authenticated")
				if c.ns != "" {
					args = append(args, "-n", c.ns)
				}
				// can-i exits 1 for "no"; the answer is on stdout.
				out, err := k.run(nil, args...)
				got := strings.TrimSpace(out)
				if got != "yes" && got != "no" {
					t.Fatalf("kubectl %s: answer %q: %v", strings.Join(args, " "), got, err)
				}
				if (got == "yes") != c.want {
					t.Errorf("%s %s in %q: %s, want %v", c.verb, c.resource, c.ns, got, c.want)
				}
			}
		})
	}
}
