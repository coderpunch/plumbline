package charts

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// The M5 render rules of Spec 10.9.4 (ADR-039; M5 CHART-1..3, Q-101,
// Q-103): egress of the event sinks and of the Merge Confidence upstream,
// the Secret mounts of the sinks and of the Mend key, the values
// api.egressEndpoints and depotHttp.egressEndpoints, the emptyDir
// remediate-spool and the ephemeral-storage limit of plumbline-api.

// m5Events sets config.events of the inline configuration.
func m5Events(js string) []string { return []string{"--set-json", "config.events=" + js} }

const (
	httpSink   = `{"sinks":["http"],"http":{"url":"https://hooks.example.com/e"}}`
	kafkaSink  = `{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1.example.com:9093, k2.example.com"}}}`
	kafkaInSvc = `{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"bootstrap.servers":"kafka.events.svc.cluster.local:9092"}}}`
	eventsHTTP = "api.secretMounts.eventsHttp=plumbline-events-http"
)

// existingConfigMap replaces the inline configuration with a ConfigMap of
// the operator (Spec 10.9.4).
var existingConfigMap = "config.existingConfigMap=x,config.checksum=" + strings.Repeat("a", 64)

// noPolicies is the minimal values with the network policies off: the
// mount rules apply whatever networkPolicies.enabled says.
func noPolicies() []string {
	return []string{"-f", minimalVal, "--set", "networkPolicies.enabled=false"}
}

// m5API renders the api side: minimal values with the network policies on.
func m5API(args ...string) []string {
	return append([]string{"-f", minimalVal, "--set", "networkPolicies.enabled=true"}, args...)
}

// m5Depot renders the depot-http side of the inline configuration of Spec
// 12.10 with Merge Confidence on.
func m5Depot(args ...string) []string {
	return inlineDepot(append([]string{"--set", "networkPolicies.enabled=true", "--set", "config.depot.mergeConfidence.enabled=true"}, args...)...)
}

// TestM5RenderRules is the table-driven render test of the M5 rules of Spec
// 10.9.4 (ADR-039): one refused and one accepted case for each rule. Each
// refusal names the value and Spec 10.9.4, and never a secret value.
func TestM5RenderRules(t *testing.T) {
	const secretValue = "s3cr3t-kafka-password"
	cases := []struct {
		name string
		args []string
		want []string // "" in want: the render passes
	}{
		// Egress of the sink http: host and port of events.http.url (default 443).
		{"http sink egress missing", m5API(append(m5Events(httpSink), "--set", eventsHTTP)...),
			[]string{"api.egressHosts", "api.egressEndpoints", "hooks.example.com:443", "config.events.http.url", "Spec 10.9.4"}},
		{"http sink egress covered", m5API(append(m5Events(httpSink), "--set", eventsHTTP, "--set", "api.egressHosts={hooks.example.com}")...), nil},
		{"http sink wrong port", m5API(append(m5Events(`{"sinks":["http"],"http":{"url":"https://hooks.example.com:8443/e"}}`),
			"--set", eventsHTTP, "--set", "api.egressHosts={hooks.example.com}")...), []string{"hooks.example.com:8443"}},
		{"http sink port entry", m5API(append(m5Events(`{"sinks":["http"],"http":{"url":"https://hooks.example.com:8443/e"}}`),
			"--set", eventsHTTP, "--set", "api.egressHosts={hooks.example.com:8443}")...), nil},
		{"http sink in cluster", m5API(append(m5Events(`{"sinks":["http"],"http":{"url":"https://receiver.events.svc:8443/e"}}`),
			"--set", eventsHTTP, "--set-json", `api.egressEndpoints=[{"namespace":"events","matchLabels":{"app":"receiver"},"ports":[8443]}]`)...), nil},
		{"http sink in cluster wrong namespace", m5API(append(m5Events(`{"sinks":["http"],"http":{"url":"https://receiver.events.svc:8443/e"}}`),
			"--set", eventsHTTP, "--set-json", `api.egressEndpoints=[{"namespace":"other","matchLabels":{"app":"receiver"},"ports":[8443]}]`)...), []string{"receiver.events.svc:8443"}},
		{"http sink in cluster wrong port", m5API(append(m5Events(`{"sinks":["http"],"http":{"url":"https://receiver.events.svc/e"}}`),
			"--set", eventsHTTP, "--set-json", `api.egressEndpoints=[{"namespace":"events","matchLabels":{"app":"receiver"},"ports":[8443]}]`)...), []string{"receiver.events.svc:443"}},
		// Egress rules apply only with networkPolicies.enabled.
		{"http sink without policies", append(noPolicies(), append(m5Events(httpSink), "--set", eventsHTTP)...), nil},
		// Egress of the sink kafka: each plain broker, default port 9092.
		{"kafka broker missing", m5API(append(m5Events(kafkaSink), "--set", "api.egressHosts={k1.example.com:9093}")...),
			[]string{"k2.example.com:9092", "config.events.kafka.producerGlobalConfig", "Spec 10.9.4"}},
		{"kafka broker without port needs host:9092", m5API(append(m5Events(kafkaSink), "--set", "api.egressHosts={k1.example.com:9093,k2.example.com}")...),
			[]string{"k2.example.com:9092"}},
		{"kafka brokers covered", m5API(append(m5Events(kafkaSink), "--set", "api.egressHosts={k1.example.com:9093,k2.example.com:9092}")...), nil},
		{"kafka broker in cluster", m5API(append(m5Events(kafkaInSvc),
			"--set-json", `api.egressEndpoints=[{"namespace":"events","matchLabels":{"app":"kafka"},"ports":[9093,9092]}]`)...), nil},
		{"kafka broker in cluster uncovered", m5API(m5Events(kafkaInSvc)...), []string{"kafka.events.svc.cluster.local:9092"}},
		{"kafka file broker list not checked", m5API(append(m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"file:///etc/kafka/brokers"}}}`),
			"--set-json", `api.extraSecretMounts=[{"secret":"kafka","mountPath":"/etc/kafka"}]`)...), nil},
		{"kafka base64 broker list not checked", m5API(m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"base64://azEuZXhhbXBsZS5jb206OTA5Mw=="}}}`)...), nil},
		// Sink not in the list: no rule.
		{"http not in sinks", m5API(m5Events(`{"sinks":["log"],"http":{"url":"https://hooks.example.com/e"}}`)...), nil},
		// Mount of the HMAC secret of the sink http, also without policies.
		{"http sink without hmac mount", append(noPolicies(), m5Events(httpSink)...),
			[]string{"api.secretMounts.eventsHttp", "api.extraSecretMounts", "/etc/plumbline/secrets/events", "Spec 10.9.4"}},
		{"http sink hmac extra mount", append(noPolicies(), append(m5Events(httpSink),
			"--set-json", `api.extraSecretMounts=[{"secret":"hmac","mountPath":"/etc/plumbline/secrets/events/"}]`)...), nil},
		{"http sink hmac elsewhere", append(noPolicies(), m5Events(`{"sinks":["http"],"http":{"url":"https://hooks.example.com/e","hmacSecretFile":"/etc/other/hmac"}}`)...), nil},
		// Mounts of the Kafka files: file:// values and plain ssl.*.location paths.
		{"kafka file value without mount", append(noPolicies(), m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1:9092","sasl.password":"file:///etc/kafka/password"}}}`)...),
			[]string{"config.events.kafka.producerGlobalConfig.sasl.password", "/etc/kafka/password", "api.extraSecretMounts", "Spec 10.9.4"}},
		{"kafka location without mount", append(noPolicies(), append(m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1:9092","ssl.ca.location":"/etc/kafka-ca/ca.pem","sasl.password":"file:///etc/kafka/password"}}}`),
			"--set-json", `api.extraSecretMounts=[{"secret":"kafka","mountPath":"/etc/kafka"}]`)...),
			[]string{"config.events.kafka.producerGlobalConfig.ssl.ca.location", "/etc/kafka-ca/ca.pem"}},
		{"kafka topic file value without mount", append(noPolicies(), m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1:9092"},"topicConfig":{"acks":"file:///etc/t/acks"}}}`)...),
			[]string{"config.events.kafka.topicConfig.acks"}},
		{"kafka files mounted", append(noPolicies(), append(m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1:9092","ssl.ca.location":"/etc/kafka/ca.pem","sasl.password":"file:///etc/kafka/password"}}}`),
			"--set-json", `api.extraSecretMounts=[{"secret":"kafka","mountPath":"/etc/kafka"}]`)...), nil},
		{"kafka mount prefix is a directory", append(noPolicies(), append(m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1:9092","sasl.password":"file:///etc/kafka-x/password"}}}`),
			"--set-json", `api.extraSecretMounts=[{"secret":"kafka","mountPath":"/etc/kafka"}]`)...), []string{"/etc/kafka-x/password"}},
		{"kafka base64 value needs no mount", append(noPolicies(), m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1:9092","sasl.password":"base64://c2VjcmV0"}}}`)...), nil},
		// The message never holds a secret value: a literal value is not a file.
		{"kafka literal secret never in a message", append(noPolicies(), m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1:9092","sasl.password":"`+secretValue+`","ssl.key.location":"/etc/k/key.pem"}}}`)...),
			[]string{"ssl.key.location"}},
		// The message never holds a secret value: a value after file:// or an
		// ssl.*.location value that is not an absolute path is not printed
		// (m5s1 chart-kafka-secret-msg).
		{"kafka file value not a path never in a message", append(noPolicies(), m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1:9092","sasl.password":"file://`+secretValue+`"}}}`)...),
			[]string{"config.events.kafka.producerGlobalConfig.sasl.password", "file://<absolute path>", "Spec 10.9.4"}},
		{"kafka location value not a path never in a message", append(noPolicies(), m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1:9092","ssl.key.location":"-----BEGIN PRIVATE KEY----- `+secretValue+`"}}}`)...),
			[]string{"config.events.kafka.producerGlobalConfig.ssl.key.location", "absolute path", "Spec 10.9.4"}},
		{"kafka file value with whitespace never in a message", append(noPolicies(), append(m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1:9092","sasl.password":"file:///etc/kafka/`+secretValue+` x"}}}`),
			"--set-json", `api.extraSecretMounts=[{"secret":"kafka","mountPath":"/etc/kafka"}]`)...),
			[]string{"config.events.kafka.producerGlobalConfig.sasl.password"}},
		// A path with .. lies under a mount only after path cleaning
		// (m5s1 chart-mount-dotdot).
		{"kafka file value leaves the mount", append(noPolicies(), append(m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1:9092","sasl.password":"file:///etc/kafka/../other/p"}}}`),
			"--set-json", `api.extraSecretMounts=[{"secret":"kafka","mountPath":"/etc/kafka"}]`)...),
			[]string{"config.events.kafka.producerGlobalConfig.sasl.password", "/etc/kafka/../other/p", "api.extraSecretMounts", "Spec 10.9.4"}},
		{"kafka location leaves the mount", append(noPolicies(), append(m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1:9092","ssl.ca.location":"/etc/kafka/../../ca.pem"}}}`),
			"--set-json", `api.extraSecretMounts=[{"secret":"kafka","mountPath":"/etc/kafka/"}]`)...),
			[]string{"config.events.kafka.producerGlobalConfig.ssl.ca.location"}},
		{"kafka file value with dot stays under the mount", append(noPolicies(), append(m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1:9092","sasl.password":"file:///etc/kafka/./sub/../password"}}}`),
			"--set-json", `api.extraSecretMounts=[{"secret":"kafka","mountPath":"/etc/kafka"}]`)...), nil},
		// toFQDNs never matches an IP address, so an egressHosts entry at an
		// IP address covers nothing (m5s1 chart-egress-ip; Spec 10.9.4 "Host
		// names", Spec 12.4.5).
		{"http sink at an IP address", m5API(append(m5Events(`{"sinks":["http"],"http":{"url":"https://10.1.2.3/e"}}`),
			"--set", eventsHTTP, "--set", "api.egressHosts={10.1.2.3}")...),
			[]string{"api.egressHosts", "10.1.2.3", "IP address", "api.egressEndpoints", "Spec 10.9.4"}},
		{"kafka broker at an IP address", m5API(append(m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"10.1.2.4:9092"}}}`),
			"--set", "api.egressHosts={10.1.2.4:9092}")...),
			[]string{"api.egressHosts", "10.1.2.4", "IP address"}},
		{"api egress entry at an IP address", m5API("--set", "api.egressHosts={hooks.example.com,192.168.0.10:9000}"),
			[]string{"api.egressHosts", "192.168.0.10", "IP address"}},
		{"depot-http egress entry at an IP address", m5Depot("--set", "depotHttp.secretMounts.mergeConfidenceKey=plumbline-mc",
			"--set", strings.TrimSuffix(depotEgress, "}")+",10.1.2.5}"),
			[]string{"depotHttp.egressHosts", "10.1.2.5", "IP address", "depotHttp.egressEndpoints"}},
		// A URL value never shows its user information: the chart reads the
		// host after the last "@" of the authority, as the URL parser of Go
		// does, and a refusal names the host and port only (Spec 9.3; m5s3
		// chart-s3-ip-secret). When a "/" or "#" of a password ends the
		// authority early, the render fails and names only the key.
		{"http sink url with user information", m5API(append(m5Events(`{"sinks":["http"],"http":{"url":"https://u:`+secretValue+` x@hooks.example.com/e"}}`),
			"--set", eventsHTTP)...), []string{"hooks.example.com:443", "config.events.http.url"}},
		{"http sink url with a slash in the password", m5API(append(m5Events(`{"sinks":["http"],"http":{"url":"https://u:`+secretValue+`/x@hooks.example.com/e"}}`),
			"--set", eventsHTTP, "--set", "api.egressHosts={hooks.example.com}")...),
			[]string{"config.events.http.url has no host name or IP address with an optional port", "Spec 10.9.4"}},
		{"mc upstream with user information", m5Depot("--set", "depotHttp.secretMounts.mergeConfidenceKey=plumbline-mc",
			"--set-json", `config.depot.mergeConfidence.upstream="https://u:`+secretValue+`%zz@mc.example.com/"`),
			[]string{"mc.example.com:443", "config.depot.mergeConfidence.upstream"}},
		{"mc upstream with a hash in the password", m5Depot("--set", "depotHttp.secretMounts.mergeConfidenceKey=plumbline-mc",
			"--set-json", `config.depot.mergeConfidence.upstream="https://u:`+secretValue+`#x@developer.mend.io/"`),
			[]string{"config.depot.mergeConfidence.upstream has no host name or IP address with an optional port", "Spec 10.9.4"}},
		// The rules apply only when the component renders (Spec 10.9.4; m5s1
		// chart-component-tests): api off with sinks that no egress entry
		// covers, no HMAC mount and an unmounted file:// value.
		{"api off skips the sink rules", m5API(append(m5Events(`{"sinks":["http","kafka"],"http":{"url":"https://hooks.example.com/e"},"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1.example.com:9093","sasl.password":"file:///etc/kafka/password"}}}`),
			"--set", "api.enabled=false")...), nil},
		// depot-http off with Merge Confidence on: no key mount and an
		// upstream that no egress entry covers.
		{"depot-http off skips the mc rules", append(inlineDepot("--set", "networkPolicies.enabled=true", "--set", "config.depot.mergeConfidence.enabled=true",
			"--set", "config.depot.mergeConfidence.upstream=https://mc.example.com/"), "--set", "depotHttp.enabled=false"), nil},
		// Merge Confidence: egress on the depot-http side, only when enabled.
		{"mc upstream default covered", m5Depot("--set", "depotHttp.secretMounts.mergeConfidenceKey=plumbline-mc"), nil},
		{"mc upstream missing", m5Depot("--set", "depotHttp.secretMounts.mergeConfidenceKey=plumbline-mc", "--set", "config.depot.mergeConfidence.upstream=https://mc.example.com/"),
			[]string{"depotHttp.egressHosts", "depotHttp.egressEndpoints", "mc.example.com:443", "config.depot.mergeConfidence.upstream", "Spec 10.9.4"}},
		{"mc upstream other port", m5Depot("--set", "depotHttp.secretMounts.mergeConfidenceKey=plumbline-mc", "--set", "config.depot.mergeConfidence.upstream=https://developer.mend.io:8443/"),
			[]string{"developer.mend.io:8443"}},
		{"mc upstream stub in cluster", m5Depot("--set", "depotHttp.secretMounts.mergeConfidenceKey=plumbline-mc",
			"--set", "config.depot.mergeConfidence.upstream=https://mend-stub.plumbline-spike.svc:8443/",
			"--set-json", `depotHttp.egressEndpoints=[{"namespace":"plumbline-spike","matchLabels":{"app.kubernetes.io/name":"plumbline-test-fakes"},"ports":[8443]}]`), nil},
		{"mc off upstream not checked", inlineDepot("--set", "networkPolicies.enabled=true", "--set", "config.depot.mergeConfidence.upstream=https://mc.example.com/"), nil},
		// Merge Confidence: mount of the key, also without policies.
		{"mc without key mount", m5Depot(), []string{"depotHttp.secretMounts.mergeConfidenceKey", "depotHttp.extraSecretMounts", "/etc/plumbline/mc", "Spec 10.9.4"}},
		{"mc key extra mount", m5Depot("--set-json", `depotHttp.extraSecretMounts=[{"secret":"mc","mountPath":"/etc/plumbline/mc"}]`), nil},
		{"mc key elsewhere", m5Depot("--set", "config.depot.mergeConfidence.keyFile=/etc/other/key"), nil},
		{"mc without key mount no policies", inlineDepot("--set", "config.depot.mergeConfidence.enabled=true"), []string{"depotHttp.secretMounts.mergeConfidenceKey"}},
		// Inline configuration only: config.existingConfigMap skips every
		// sink and Merge Confidence rule (the roles check CHK-15 and CHK-16,
		// and IN-17 reviews the lists).
		{"existing ConfigMap", m5API(append(m5Events(`{"sinks":["http","kafka"],"http":{"url":"https://hooks.example.com/e"},"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1:9092","sasl.password":"file:///x/p"}}}`),
			"--set", existingConfigMap)...), nil},
		// The IPv4 rule for egressHosts entries reads only chart values, so it
		// applies whatever the configuration source: with
		// config.existingConfigMap no role check sees the lists, and IN-17
		// compares only depotHttp.egressHosts with depot.http.hosts (Spec
		// 10.9.4, Spec 12.4.5; m5s3 chart-ip-existingcm).
		{"existing ConfigMap, api egress entry at an IP address", m5API("--set", existingConfigMap, "--set", "api.egressHosts={hooks.example.com,10.1.2.3}"),
			[]string{"api.egressHosts", "10.1.2.3", "IP address", "api.egressEndpoints", "Spec 10.9.4"}},
		{"existing ConfigMap, depot-http egress entry at an IP address", m5API("--set", existingConfigMap, "--set", "depotHttp.enabled=true",
			"--set", strings.TrimSuffix(depotEgress, "}")+",10.1.2.5}"),
			[]string{"depotHttp.egressHosts", "10.1.2.5", "IP address", "depotHttp.egressEndpoints", "Spec 10.9.4"}},
		{"existing ConfigMap, host name entries", m5API("--set", existingConfigMap, "--set", "depotHttp.enabled=true", "--set", depotEgress,
			"--set", "api.egressHosts={hooks.example.com,k1.example.com:9093}"), nil},
		// Values schema of egressEndpoints.
		{"endpoint without labels", m5API("--set-json", `api.egressEndpoints=[{"namespace":"n","matchLabels":{},"ports":[1]}]`), []string{"matchLabels"}},
		{"endpoint without ports", m5API("--set-json", `api.egressEndpoints=[{"namespace":"n","matchLabels":{"a":"b"},"ports":[]}]`), []string{"ports"}},
		{"endpoint port 0", m5API("--set-json", `depotHttp.egressEndpoints=[{"namespace":"n","matchLabels":{"a":"b"},"ports":[0]}]`), []string{"ports"}},
		{"endpoint without namespace", m5API("--set-json", `api.egressEndpoints=[{"matchLabels":{"a":"b"},"ports":[1]}]`), []string{"namespace"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := render(t, mainChart, tc.args...)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("render refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("render passed, want a refusal that names %q", tc.want)
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("refusal %q does not name %q", err, w)
				}
			}
			if strings.Contains(err.Error(), secretValue) {
				t.Errorf("refusal %q holds a secret value (Spec 10.9.4)", err)
			}
		})
	}
}

// TestEgressEndpointsRender checks the values api.egressEndpoints and
// depotHttp.egressEndpoints of Spec 10.9.4 (ADR-039): one toEndpoints rule
// for each entry with the label k8s:io.kubernetes.pod.namespace set to
// namespace, the given labels and the ports on TCP; the default [] adds no
// rule.
func TestEgressEndpointsRender(t *testing.T) {
	const entries = `[{"namespace":"events","matchLabels":{"app":"receiver","tier":"x"},"ports":[8443,9092]},{"namespace":"n2","matchLabels":{"a":"b"},"ports":[1]}]`
	for _, c := range []struct{ comp, policy string }{{"api", "plumbline-api"}, {"depotHttp", "depot-http"}} {
		t.Run(c.comp, func(t *testing.T) {
			base := inlineDepot("--set", "networkPolicies.enabled=true")
			plain := find(t, mustRender(t, mainChart, base...), "CiliumNetworkPolicy", c.policy)
			docs := mustRender(t, mainChart, append(base, "--set-json", c.comp+".egressEndpoints="+entries)...)
			pol := find(t, docs, "CiliumNetworkPolicy", c.policy)
			before := get(plain, "spec", "egress").([]any)
			after := get(pol, "spec", "egress").([]any)
			if len(after) != len(before)+2 {
				t.Fatalf("%s egress has %d rules, want %d (one for each entry)", c.policy, len(after), len(before)+2)
			}
			want := []any{
				map[string]any{
					"toEndpoints": []any{map[string]any{"matchLabels": map[string]any{"k8s:io.kubernetes.pod.namespace": "events", "app": "receiver", "tier": "x"}}},
					"toPorts":     []any{map[string]any{"ports": []any{map[string]any{"port": "8443", "protocol": "TCP"}, map[string]any{"port": "9092", "protocol": "TCP"}}}},
				},
				map[string]any{
					"toEndpoints": []any{map[string]any{"matchLabels": map[string]any{"k8s:io.kubernetes.pod.namespace": "n2", "a": "b"}}},
					"toPorts":     []any{map[string]any{"ports": []any{map[string]any{"port": "1", "protocol": "TCP"}}}},
				},
			}
			if got := after[len(before):]; !reflect.DeepEqual(got, want) {
				t.Errorf("%s egressEndpoints rules\n got %v\nwant %v", c.policy, got, want)
			}
			// The namespace label wins over the same key in matchLabels.
			docs = mustRender(t, mainChart, append(base, "--set-json",
				c.comp+`.egressEndpoints=[{"namespace":"events","matchLabels":{"k8s:io.kubernetes.pod.namespace":"other"},"ports":[1]}]`)...)
			rules := get(find(t, docs, "CiliumNetworkPolicy", c.policy), "spec", "egress").([]any)
			if ns := get(get(rules[len(rules)-1], "toEndpoints").([]any)[0], "matchLabels", "k8s:io.kubernetes.pod.namespace"); ns != "events" {
				t.Errorf("namespace label %v, want events", ns)
			}
		})
	}
}

// TestRemediateSpool checks Spec 10.9.4 and Spec 10.2.3 (ADR-039): the
// plumbline-api Pod has the emptyDir remediate-spool with sizeLimit 512Mi,
// mounted at the spool directory of the scan (internal/remediate/scan
// DefaultSpoolDir), and the container default ephemeral-storage limit is
// 1Gi. The values example of Spec 12.4.2 has the same limit.
func TestRemediateSpool(t *testing.T) {
	for _, args := range [][]string{{"-f", minimalVal}, appsValues()} {
		d := find(t, mustRender(t, mainChart, args...), "Deployment", "plumbline-api")
		if got := get(volumes(d)["remediate-spool"], "emptyDir", "sizeLimit"); got != "512Mi" {
			t.Errorf("%v: remediate-spool sizeLimit %v, want 512Mi", args, got)
		}
		if got := mountPath(t, d, "remediate-spool"); got != "/var/lib/plumbline/remediate-spool" {
			t.Errorf("%v: remediate-spool mounted at %v", args, got)
		}
		if got := get(container(t, d), "resources", "limits", "ephemeral-storage"); got != "1Gi" {
			t.Errorf("%v: api ephemeral-storage limit %v, want 1Gi (Spec 10.2.3)", args, got)
		}
	}
	for _, d := range workloads(mustRender(t, mainChart, appsValues()...)) {
		if get(d, "metadata", "name") != "plumbline-api" && volumes(d)["remediate-spool"] != nil {
			t.Errorf("%v has the volume remediate-spool", get(d, "metadata", "name"))
		}
	}
}

// TestM5SecretsPerComponent is the M5 part of DT-04 (Spec 10.9.4, ADR-013):
// the Mend key Secret (mc-key) is only in the depot-http StatefulSet, at
// /etc/plumbline/mc with the key key; the Secret of the sink http
// (events-http) is only in the api Deployment, at
// /etc/plumbline/secrets/events with the key http-hmac.
func TestM5SecretsPerComponent(t *testing.T) {
	docs := mustRender(t, mainChart, m5Depot("--set", "depotHttp.secretMounts.mergeConfidenceKey=plumbline-mc",
		"--set", eventsHTTP, "--set-json", "config.events="+httpSink, "--set", "api.egressHosts={hooks.example.com}")...)
	for _, c := range []struct{ secret, vol, owner, dir, key string }{
		{"plumbline-mc", "mc-key", "depot-http", "/etc/plumbline/mc", "key"},
		{"plumbline-events-http", "events-http", "plumbline-api", "/etc/plumbline/secrets/events", "http-hmac"},
	} {
		found := 0
		for _, d := range workloads(docs) {
			for name, v := range volumes(d) {
				if get(v, "secret", "secretName") != c.secret {
					continue
				}
				found++
				if get(d, "metadata", "name") != c.owner || name != c.vol {
					t.Errorf("%v mounts the Secret %s as %s, want only %s (%s)", get(d, "metadata", "name"), c.secret, name, c.owner, c.vol)
					continue
				}
				if items := fmt.Sprint(get(v, "secret", "items")); items != fmt.Sprintf("[map[key:%s path:%s]]", c.key, c.key) {
					t.Errorf("%s items %s", c.vol, items)
				}
				if got := mountPath(t, d, c.vol); got != c.dir {
					t.Errorf("%s mounted at %v, want %s", c.vol, got, c.dir)
				}
			}
		}
		if found != 1 {
			t.Errorf("the Secret %s is in %d workloads, want 1 (%s)", c.secret, found, c.owner)
		}
	}
}
