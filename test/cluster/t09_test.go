//go:build cluster

package cluster

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The two work disks of a job Pod (Spec 5.2.2) and their mount paths in the
// container renovate.
var t09Volumes = []struct{ name, path string }{{"tmp", "/tmp"}, {"containerbase", "/opt/containerbase"}}

// t09Peaks holds the highest sampled use of each work disk of one job.
type t09Peaks struct {
	kubelet map[string]float64 // volume name -> bytes, from the kubelet summary API
	df      map[string]float64 // volume name -> bytes, from df in the job container
	samples int
}

// kubeletVolumes reads the use of the emptyDir volumes of a Pod from the
// kubelet summary API of its node (node proxy, /stats/summary).
func (k kube) kubeletVolumes(node, pod string) (map[string]float64, error) {
	out, err := k.run(nil, "get", "--raw", "/api/v1/nodes/"+node+"/proxy/stats/summary")
	if err != nil {
		return nil, err
	}
	var sum struct {
		Pods []struct {
			PodRef struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"podRef"`
			Volume []struct {
				Name      string   `json:"name"`
				UsedBytes *float64 `json:"usedBytes"`
			} `json:"volume"`
		} `json:"pods"`
	}
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		return nil, err
	}
	used := map[string]float64{}
	for _, p := range sum.Pods {
		if p.PodRef.Name != pod || p.PodRef.Namespace != jobNS {
			continue
		}
		for _, v := range p.Volume {
			if v.UsedBytes != nil {
				used[v.Name] = *v.UsedBytes
			}
		}
	}
	return used, nil
}

// dfVolumes runs df in the container renovate of the job Pod. The kubelet can
// see the Kata emptyDir in another way, so T9 records both sources.
func (k kube) dfVolumes(pod string) (map[string]float64, error) {
	args := []string{"-n", jobNS, "exec", pod, "-c", "renovate", "--", "df", "-P", "-B1"}
	for _, v := range t09Volumes {
		args = append(args, v.path)
	}
	out, err := k.run(nil, args...)
	if err != nil {
		return nil, err
	}
	used := map[string]float64{}
	for _, line := range strings.Split(out, "\n")[1:] {
		f := strings.Fields(line)
		if len(f) < 6 {
			continue
		}
		n, err := strconv.ParseFloat(f[2], 64)
		if err != nil {
			continue
		}
		for _, v := range t09Volumes {
			if f[5] == v.path {
				used[v.name] = n
			}
		}
	}
	return used, nil
}

// TestT09JobTimeMemoryDisk records the run time, the memory peak and the work
// disk use of each repository of H3X_T9_REPOS (T9, FR-EXEC-015, FR-OPS-012,
// NFR-SCALE-004). It runs one job at a time. The memory peak is the highest
// container_memory_working_set_bytes of the Pod sandbox (container="", Spec
// 10.4.9); it contains the VM overhead. The emptyDir use is sampled each 10 s
// from two sources, the kubelet summary API and df in the job container
// (M2 Q-80: both). The end value job_result.disk_used_bytes of the wrapper is
// a lower bound of the peak (Spec 5.3.5). T9 is a measurement: the test fails
// only if a value is absent. The owner sets the classes from the logged table
// (Spec 5.15, Section 13.3.2).
func TestT09JobTimeMemoryDisk(t *testing.T) {
	a, k := newAPI(t), newKube(t)
	v := need(t, envT9Repos, envPromURL)
	repos := list(v[envT9Repos])
	const mib = 1 << 20
	type row struct {
		repo, job, class    string
		durationMs          int64
		memPeak             float64
		peaks               t09Peaks
		endDisk             int64
		endDiskKnown, memOK bool
	}
	var rows []row
	for _, repo := range repos {
		id := a.enqueue(t, repo)
		a.cancelAtEnd(t, id)
		d := a.waitRunning(t, id, 30*time.Minute)
		pod, node := *d.PodName, *d.NodeName
		started := time.Now()
		p := t09Peaks{kubelet: map[string]float64{}, df: map[string]float64{}}
		for {
			if j := a.job(t, id); j.State == "finished" {
				d = j
				break
			}
			if time.Since(started) > 90*time.Minute {
				t.Fatalf("job %s of %s: still active after 90 min", id, repo)
			}
			p.samples++
			if used, err := k.kubeletVolumes(node, pod); err == nil {
				for n, b := range used {
					p.kubelet[n] = max(p.kubelet[n], b)
				}
			}
			if used, err := k.dfVolumes(pod); err == nil {
				for n, b := range used {
					p.df[n] = max(p.df[n], b)
				}
			}
			time.Sleep(10 * time.Second)
		}
		r := row{repo: repo, job: id, peaks: p}
		if d.SizeClass != nil {
			r.class = *d.SizeClass
		}
		if d.DurationMS != nil {
			r.durationMs = *d.DurationMS
		}
		if d.Result != nil && d.Result.DiskUsedBytes != nil {
			r.endDisk, r.endDiskKnown = *d.Result.DiskUsedBytes, true
		}
		q := `max(max_over_time(container_memory_working_set_bytes{namespace="` + jobNS + `", pod="` + pod +
			`", container=""}[` + promRange(started.Add(-5*time.Minute), time.Now()) + `]))`
		r.memPeak, r.memOK = promValue(t, v[envPromURL], q)
		if !r.memOK {
			t.Errorf("job %s of %s: no container_memory_working_set_bytes series of the Pod sandbox (container=\"\")", id, repo)
		}
		if len(p.kubelet) == 0 && len(p.df) == 0 {
			t.Errorf("job %s of %s: no emptyDir sample from the kubelet summary or from df", id, repo)
		}
		if d.DurationMS == nil {
			t.Errorf("job %s of %s: no durationMs", id, repo)
		}
		rows = append(rows, r)
	}

	t.Logf("%-28s %-36s %-5s %12s %14s %16s %16s %14s %14s %14s",
		"repository", "job", "class", "duration (s)", "memory (MiB)", "kubelet tmp (MiB)", "kubelet cb (MiB)",
		"df tmp (MiB)", "df cb (MiB)", "end disk (MiB)")
	for _, r := range rows {
		end := "absent"
		if r.endDiskKnown {
			end = strconv.FormatFloat(float64(r.endDisk)/mib, 'f', 1, 64)
		}
		t.Logf("%-28s %-36s %-5s %12.1f %14.1f %16.1f %16.1f %14.1f %14.1f %14s",
			r.repo, r.job, r.class, float64(r.durationMs)/1000, r.memPeak/mib,
			r.peaks.kubelet["tmp"]/mib, r.peaks.kubelet["containerbase"]/mib,
			r.peaks.df["tmp"]/mib, r.peaks.df["containerbase"]/mib, end)
		// Spec 5.3.5: the end value is a lower bound of the peak. It is the
		// largest usedBytes of the disks (Spec 7.5). A higher end value than
		// each sampled peak shows that the sampling missed the peak.
		peak := max(r.peaks.kubelet["tmp"], r.peaks.kubelet["containerbase"], r.peaks.df["tmp"], r.peaks.df["containerbase"])
		if r.endDiskKnown && float64(r.endDisk) > peak {
			t.Logf("  %s: the end value is above the sampled peak (%d samples): record the end value as the peak", r.repo, r.peaks.samples)
		}
	}
}
