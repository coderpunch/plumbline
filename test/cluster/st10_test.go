//go:build cluster

package cluster

import (
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// probeScript runs in the container renovate of a job Pod with the Node.js of
// the job image. It opens one TCP connection to each target, in parallel,
// and prints one JSON object: the target ID to connected, timeout or the
// error code (for example ECONNREFUSED or ENOTFOUND).
const probeScript = `
const net = require('net');
const targets = JSON.parse(process.argv[1]);
const out = {};
let open = targets.length;
for (const x of targets) {
  let done = false;
  const s = net.connect({host: x.host, port: x.port});
  const finish = (r) => {
    if (done) return;
    done = true;
    out[x.id] = r;
    s.destroy();
    if (--open === 0) console.log(JSON.stringify(out));
  };
  s.setTimeout(x.timeoutMs, () => finish('timeout'));
  s.on('connect', () => finish('connected'));
  s.on('error', (e) => finish(e.code || 'error'));
}
`

// probeTimeout is the connect timeout of one probe. An address that the
// network policy drops gives no answer, so the probe must time out.
const probeTimeout = 5 * time.Second

type probe struct {
	ID        string `json:"id"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	TimeoutMs int    `json:"timeoutMs"`
	allowed   bool
}

// serviceByName returns the first Service of the namespace with the label
// app.kubernetes.io/name, or nil (depot-kv and depot-http are M2).
func serviceByName(t *testing.T, k kube, ns, name string) *corev1.Service {
	t.Helper()
	var l corev1.ServiceList
	k.getJSON(t, &l, "-n", ns, "get", "services", "-l", "app.kubernetes.io/name="+name)
	for i := range l.Items {
		if l.Items[i].Spec.ClusterIP != "" && l.Items[i].Spec.ClusterIP != corev1.ClusterIPNone {
			return &l.Items[i]
		}
	}
	return nil
}

func nodeAddress(n corev1.Node) string {
	for _, a := range n.Status.Addresses {
		if a.Type == corev1.NodeInternalIP {
			return a.Address
		}
	}
	return ""
}

// TestST10NetworkPolicyFromKataJob probes the network from the container of
// a running Kata job Pod (ST-10, Spec 5.7, Spec 11.14). The targets of the
// base profile (kube-dns, the job API port 8444 and, when deployed, depot-kv
// on 6379 and depot-http on 8443) and a public host on 443 (profile
// public443) must connect. The LAN, a node, a Pod, a Service port that the
// policy does not allow, the API server Service, the metadata address and a
// public host on port 80 must time out.
func TestST10NetworkPolicyFromKataJob(t *testing.T) {
	a, k := newAPI(t), newKube(t)
	repo := sandboxRepos(t, 1)[0]
	lan := need(t, envLANTargets)[envLANTargets]

	ms := int(probeTimeout / time.Millisecond)
	var probes []probe
	add := func(id, host string, port int, allowed bool) {
		if host == "" {
			t.Fatalf("probe %s has no address", id)
		}
		probes = append(probes, probe{ID: id, Host: host, Port: port, TimeoutMs: ms, allowed: allowed})
	}

	// Allowed targets (Spec 5.7.1, base profile and public443). The names
	// need DNS, so they also check kube-dns over UDP.
	dns := k.must(t, "-n", "kube-system", "get", "services", "-l", "k8s-app=kube-dns", "-o", "jsonpath={.items[0].spec.clusterIP}")
	if dns == "" {
		t.Fatal("no kube-dns Service in kube-system")
	}
	add("kube-dns tcp/53", dns, 53, true)
	apiSvc := serviceByName(t, k, appsNS, "plumbline-api")
	if apiSvc == nil {
		t.Fatal("no Service with the label app.kubernetes.io/name=plumbline-api in plumbline")
	}
	add("job API 8444", apiSvc.Name+"."+appsNS+".svc", 8444, true)
	if s := serviceByName(t, k, appsNS, "depot-kv"); s != nil {
		add("depot-kv 6379", s.Name+"."+appsNS+".svc", 6379, true)
	}
	if s := serviceByName(t, k, appsNS, "depot-http"); s != nil {
		add("depot-http 8443", s.Name+"."+appsNS+".svc", 8443, true)
	}
	add("api.github.com 443", "api.github.com", 443, true)

	// Refused targets: they must time out.
	add("plumbline-api 8080 (port outside the profile)", apiSvc.Spec.ClusterIP, 8080, false)
	add("API server Service", k.must(t, "-n", "default", "get", "service", "kubernetes", "-o", "jsonpath={.spec.clusterIP}"), 443, false)
	add("metadata 80", "169.254.169.254", 80, false)
	add("metadata 443", "169.254.169.254", 443, false)
	add("github.com 80 (no port 80)", "github.com", 80, false)
	for i, hp := range strings.Split(lan, ",") {
		host, port, err := net.SplitHostPort(strings.TrimSpace(hp))
		if err != nil {
			t.Fatalf("%s: %q is not host:port", envLANTargets, hp)
		}
		p, err := strconv.Atoi(port)
		if err != nil {
			t.Fatalf("%s: %q has no port number", envLANTargets, hp)
		}
		add(fmt.Sprintf("LAN %d %s", i, hp), host, p, false)
	}
	for _, c := range k.pods(t, systemNS, "app.kubernetes.io/name=plumbline-controller") {
		if c.Status.PodIP != "" {
			add("Pod "+c.Name+" 9090", c.Status.PodIP, 9090, false)
			break
		}
	}

	id := a.enqueue(t, repo)
	a.cancelAtEnd(t, id)
	d := a.waitRunning(t, id, 10*time.Minute)
	pod := k.pod(t, jobNS, *d.PodName)
	if pod == nil {
		t.Fatalf("job %s: Pod %s does not exist in state running", id, *d.PodName)
	}
	k.checkKataPod(t, pod)
	// Its own node and one other node, at the kubelet port.
	add("node "+pod.Spec.NodeName+" 10250", nodeAddress(k.node(t, pod.Spec.NodeName)), 10250, false)
	for _, n := range k.readyKataNodes(t) {
		if n != pod.Spec.NodeName {
			add("node "+n+" 10250", nodeAddress(k.node(t, n)), 10250, false)
			break
		}
	}

	targets, err := json.Marshal(probes)
	if err != nil {
		t.Fatal(err)
	}
	out, err := k.run(nil, "-n", jobNS, "exec", *d.PodName, "-c", "renovate", "--", "node", "-e", probeScript, string(targets))
	if err != nil {
		t.Fatalf("probe in Pod %s: %v", *d.PodName, err)
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &got); err != nil {
		t.Fatalf("probe output %q: %v", out, err)
	}
	for _, p := range probes {
		r := got[p.ID]
		t.Logf("%-50s %s:%d %s", p.ID, p.Host, p.Port, r)
		switch {
		case p.allowed && r != "connected":
			t.Errorf("%s (%s:%d): %s, want connected", p.ID, p.Host, p.Port, r)
		case !p.allowed && r != "timeout":
			t.Errorf("%s (%s:%d): %s, want timeout (the policy drops the packets)", p.ID, p.Host, p.Port, r)
		}
	}
}
