//go:build kind

package kind

import (
	"regexp"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// labelRe reads one label pair of a series in the text format.
var labelRe = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)="((?:[^"\\]|\\.)*)"`)

// seriesLabels returns the labels of the series of name in the text format
// whose labels include each pair of match.
func seriesLabels(text, name string, match map[string]string) []map[string]string {
	var out []map[string]string
	for _, l := range strings.Split(text, "\n") {
		rest, ok := strings.CutPrefix(l, name+"{")
		if !ok {
			continue
		}
		end := strings.LastIndexByte(rest, '}')
		if end < 0 {
			continue
		}
		labels := map[string]string{}
		for _, m := range labelRe.FindAllStringSubmatch(rest[:end], -1) {
			labels[m[1]] = m[2]
		}
		all := true
		for k, v := range match {
			all = all && labels[k] == v
		}
		if all {
			out = append(out, labels)
		}
	}
	return out
}

// checkJobInfoJoin is the M2 part of KT-01 (Spec 13.2, Spec 10.4.5,
// Spec 10.4.9, FR-OPS-012, ADR-031): while the job Pod runs, the leader
// exports plumbline_job_info{job_pod, job_id, class} 1, and the kubelet
// (cAdvisor) exports the series of the Pod cgroup with container="". Their
// join on the Pod name (job_pod = pod) gives the job ID and the size class.
func checkJobInfoJoin(t *testing.T, pod *corev1.Pod, jobID, class string) {
	t.Helper()
	var info []map[string]string
	if err := waitFor(time.Minute, func() (bool, error) {
		p, _ := leader(t)
		text, err := kubectl(t, nil, "get", "--raw", "/api/v1/namespaces/"+controllerNS+"/pods/"+p+":9090/proxy/metrics")
		if err != nil {
			return false, nil
		}
		info = seriesLabels(text, "plumbline_job_info", map[string]string{"job_pod": pod.Name})
		return len(info) == 1, nil
	}); err != nil {
		t.Errorf("plumbline_job_info{job_pod=%q}: %d series, want 1: %v", pod.Name, len(info), err)
		return
	}
	var cadvisor []map[string]string
	if err := waitFor(2*time.Minute, func() (bool, error) {
		text, err := kubectl(t, nil, "get", "--raw", "/api/v1/nodes/"+pod.Spec.NodeName+"/proxy/metrics/cadvisor")
		if err != nil {
			return false, nil
		}
		cadvisor = seriesLabels(text, "container_memory_working_set_bytes",
			map[string]string{"container": "", "namespace": jobNS, "pod": pod.Name})
		return len(cadvisor) > 0, nil
	}); err != nil {
		t.Errorf("no cAdvisor series container_memory_working_set_bytes{container=\"\",pod=%q} on node %s: %v", pod.Name, pod.Spec.NodeName, err)
		return
	}
	// The join of the recording rules: on(pod) with job_pod renamed to pod.
	joined := 0
	for _, c := range cadvisor {
		for _, i := range info {
			if c["pod"] != i["job_pod"] {
				continue
			}
			joined++
			if i["job_id"] != jobID || i["class"] != class {
				t.Errorf("the join on the Pod %s gives job %q class %q, want %s %s", pod.Name, i["job_id"], i["class"], jobID, class)
			}
		}
	}
	if joined == 0 {
		t.Errorf("plumbline_job_info and the cAdvisor series of %s do not join on the Pod name", pod.Name)
	}
}
