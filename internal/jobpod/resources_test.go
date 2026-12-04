package jobpod

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/coderpunch/plumbline/internal/config"
)

type classRow struct {
	cpuReq, cpuLim, memory, tmp, containerbase, ephReq, ephLim string
	nodeMaxMiB                                                 int
}

// specClasses parses the table of Spec 5.6.1, so that the test fails when
// the code and the spec differ.
func specClasses(t *testing.T) map[string]classRow {
	t.Helper()
	f, err := os.Open(specFile)
	if err != nil {
		t.Fatalf("open spec: %v", err)
	}
	defer f.Close()
	out := map[string]classRow{}
	sc := bufio.NewScanner(f)
	var in bool
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "### ") {
			in = line == "### 5.6.1 Size classes"
			continue
		}
		if !in || !strings.HasPrefix(line, "| `") {
			continue
		}
		cells := strings.Split(line, "|")
		cell := func(i int) string { return strings.TrimSpace(cells[i]) }
		name := strings.Trim(strings.Fields(cell(1))[0], "`")
		cpu := strings.Split(cell(2), " / ")
		eph := strings.Split(cell(6), " / ")
		mib, err := strconv.Atoi(cell(7))
		if err != nil || len(cpu) != 2 || len(eph) != 2 {
			t.Fatalf("cannot parse the row %q of Spec 5.6.1", line)
		}
		out[name] = classRow{cpuReq: cpu[0], cpuLim: cpu[1], memory: cell(3), tmp: strings.Trim(cell(4), "`"),
			containerbase: cell(5), ephReq: eph[0], ephLim: eph[1], nodeMaxMiB: mib}
	}
	if len(out) != 3 {
		t.Fatalf("Spec 5.6.1 has %d classes, want s, m and l", len(out))
	}
	return out
}

// TestSizeClasses checks for each class of Spec 5.6.1 that the default
// limits.classes equal the table and that the Pod has the table values:
// requests and limits of both containers, the memory request equal to the
// limit, the init values 100m/1, the class memory and 64Mi, and the two
// sizeLimit values.
func TestSizeClasses(t *testing.T) {
	rows := specClasses(t)
	for name, row := range rows {
		t.Run(name, func(t *testing.T) {
			sc := config.DefaultClasses()[name]
			if sc.NodeMaxMemoryMiB != row.nodeMaxMiB {
				t.Errorf("nodeMaxMemoryMiB = %d, Spec 5.6.1 has %d", sc.NodeMaxMemoryMiB, row.nodeMaxMiB)
			}
			in := testJobPod()
			in.Class, in.Size = name, sc
			p := mustJobPod(t, in)
			if p.Labels[LabelClass] != name {
				t.Errorf("label class = %q", p.Labels[LabelClass])
			}
			c, ic := p.Spec.Containers[0].Resources, p.Spec.InitContainers[0].Resources
			for _, x := range []struct {
				what string
				got  corev1.ResourceList
				key  corev1.ResourceName
				want string
			}{
				{"renovate cpu request", c.Requests, corev1.ResourceCPU, row.cpuReq},
				{"renovate cpu limit", c.Limits, corev1.ResourceCPU, row.cpuLim},
				{"renovate memory request", c.Requests, corev1.ResourceMemory, row.memory},
				{"renovate memory limit", c.Limits, corev1.ResourceMemory, row.memory},
				{"renovate ephemeral request", c.Requests, corev1.ResourceEphemeralStorage, row.ephReq},
				{"renovate ephemeral limit", c.Limits, corev1.ResourceEphemeralStorage, row.ephLim},
				{"prepare cpu request", ic.Requests, corev1.ResourceCPU, "100m"},
				{"prepare cpu limit", ic.Limits, corev1.ResourceCPU, "1"},
				{"prepare memory request", ic.Requests, corev1.ResourceMemory, row.memory},
				{"prepare memory limit", ic.Limits, corev1.ResourceMemory, row.memory},
				{"prepare ephemeral request", ic.Requests, corev1.ResourceEphemeralStorage, "64Mi"},
				{"prepare ephemeral limit", ic.Limits, corev1.ResourceEphemeralStorage, "64Mi"},
			} {
				v := x.got[x.key]
				if v.Cmp(q(x.want)) != 0 {
					t.Errorf("%s = %s, Spec 5.6.1 has %s", x.what, v.String(), x.want)
				}
			}
			if v := p.Spec.Volumes[0].EmptyDir.SizeLimit; v.Cmp(q(row.tmp)) != 0 {
				t.Errorf("tmp sizeLimit = %s, Spec 5.6.1 has %s", v, row.tmp)
			}
			if v := p.Spec.Volumes[1].EmptyDir.SizeLimit; v.Cmp(q(row.containerbase)) != 0 {
				t.Errorf("containerbase sizeLimit = %s, Spec 5.6.1 has %s", v, row.containerbase)
			}
			// Spec 5.6.1: the ephemeral limit is larger than the sum of the two sizeLimit values.
			sum := q(row.tmp)
			sum.Add(q(row.containerbase))
			if el := c.Limits[corev1.ResourceEphemeralStorage]; el.Cmp(sum) <= 0 {
				t.Errorf("ephemeral limit %s is not larger than tmp + containerbase %s", el.String(), sum.String())
			}
		})
	}
}

// TestSizeClassAboveAdmissionCaps: a class above class l (job Pod) or class s
// (check Pod) is refused before the API call (Spec 5.6.1, Spec 5.8.1).
func TestSizeClassAboveAdmissionCaps(t *testing.T) {
	in := testJobPod()
	in.Size.Memory = "9Gi"
	if _, err := BuildJobPod(in); err == nil {
		t.Errorf("BuildJobPod accepted a memory of 9Gi above class l")
	}
	in = testJobPod()
	in.Size.CPULimit = "500m"
	if _, err := BuildJobPod(in); err == nil {
		t.Errorf("BuildJobPod accepted a cpu limit below the 1 CPU of prepare")
	}
	ck := testCheckPod()
	ck.SizeS = config.DefaultClasses()["m"]
	if _, err := BuildCheckPod(ck); err == nil {
		t.Errorf("BuildCheckPod accepted class m")
	}
}

// TestDeadlines: activeDeadlineSeconds is jobTimeoutMinutes x 60, from 1 to
// 50 minutes (Spec 5.6.3); the check Pod has 300 s (Spec 5.16.4); the grace
// is at most 60 s (Spec 5.8.1).
func TestDeadlines(t *testing.T) {
	for _, tc := range []struct {
		minutes int
		want    int64
		ok      bool
	}{
		{30, 1800, true}, {1, 60, true}, {50, 3000, true}, {51, 0, false}, {0, 0, false}, {-1, 0, false},
	} {
		got, err := ActiveDeadlineSeconds(tc.minutes)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("ActiveDeadlineSeconds(%d) = %d, %v; want %d, ok %v", tc.minutes, got, err, tc.want, tc.ok)
		}
		in := testJobPod()
		in.TimeoutMinutes = tc.minutes
		p, err := BuildJobPod(in)
		if (err == nil) != tc.ok {
			t.Errorf("BuildJobPod with %d minutes: err = %v, want ok %v", tc.minutes, err, tc.ok)
		}
		if err == nil && *p.Spec.ActiveDeadlineSeconds != tc.want {
			t.Errorf("activeDeadlineSeconds = %d, want %d", *p.Spec.ActiveDeadlineSeconds, tc.want)
		}
	}
	if p := mustCheckPod(t, testCheckPod()); *p.Spec.ActiveDeadlineSeconds != 300 {
		t.Errorf("check Pod activeDeadlineSeconds = %d, want 300", *p.Spec.ActiveDeadlineSeconds)
	}
	in := testJobPod()
	in.TerminationGrace = 61 * time.Second
	if _, err := BuildJobPod(in); err == nil {
		t.Errorf("BuildJobPod accepted a grace of 61s")
	}
}
