package config

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestKafkaKeysMatchSpec is UT-01 for Spec 7.9 (M5 Q-6): KafkaKeys holds
// exactly the rows of the "Global key" and the "Topic key" tables, with
// their aliases, so CHK-15 and the kafka sink read one table.
func TestKafkaKeysMatchSpec(t *testing.T) {
	b, err := os.ReadFile("../../docs/specification/07-api-reporting-events.md")
	if err != nil {
		t.Fatal(err)
	}
	cell := regexp.MustCompile("`([^`]+)`")
	want := map[string]string{} // "g:name" or "t:name" -> alias
	for _, table := range []struct{ header, prefix string }{
		{"| Global key | Alias |", "g:"},
		{"| Topic key | Alias |", "t:"},
	} {
		i := strings.Index(string(b), table.header)
		if i < 0 {
			t.Fatalf("Spec 7.9 has no table %q", table.header)
		}
		lines := strings.Split(string(b[i:]), "\n")[2:]
		for _, l := range lines {
			if !strings.HasPrefix(l, "|") {
				break
			}
			cols := strings.Split(l, "|")
			alias := ""
			if m := cell.FindStringSubmatch(cols[2]); m != nil {
				alias = m[1]
			}
			for _, m := range cell.FindAllStringSubmatch(cols[1], -1) {
				want[table.prefix+m[1]] = alias
			}
		}
	}
	got := map[string]string{}
	for _, k := range KafkaKeys {
		p := "g:"
		if k.Topic {
			p = "t:"
		}
		if _, dup := got[p+k.Name]; dup {
			t.Errorf("KafkaKeys lists %s%s twice", p, k.Name)
		}
		got[p+k.Name] = k.Alias
	}
	if len(got) != len(want) {
		t.Errorf("KafkaKeys has %d keys, Spec 7.9 %d: %v / %v", len(got), len(want), got, want)
	}
	for k, alias := range want {
		if g, ok := got[k]; !ok || g != alias {
			t.Errorf("%s: KafkaKeys alias %q (present %v), Spec 7.9 %q", k, g, ok, alias)
		}
	}
	// Spec 7.9 and Spec 9.2: the secret keys must be file:// values; the
	// location keys take a plain path (M5 Q-48).
	for _, k := range KafkaKeys {
		if k.Secret != (k.Name == "sasl.password" || k.Name == "ssl.key.password") {
			t.Errorf("%s: Secret = %v", k.Name, k.Secret)
		}
		if k.Location != strings.HasSuffix(k.Name, ".location") {
			t.Errorf("%s: Location = %v", k.Name, k.Location)
		}
	}
}

// TestLookupKafkaKey: a key and its alias find the same entry; a key of the
// other map does not (Spec 7.9).
func TestLookupKafkaKey(t *testing.T) {
	for _, tc := range []struct {
		topic    bool
		key, nam string
		ok       bool
	}{
		{false, "bootstrap.servers", "metadata.broker.list", true},
		{false, "linger.ms", "queue.buffering.max.ms", true},
		{false, "compression.type", "compression.codec", true},
		{true, "compression.codec", "compression.codec", true},
		{true, "acks", "request.required.acks", true},
		{false, "acks", "", false},
		{true, "client.id", "", false},
		{false, "socket.timeout.ms", "", false},
	} {
		k, ok := LookupKafkaKey(tc.topic, tc.key)
		if ok != tc.ok || k.Name != tc.nam || (ok && k.Topic != tc.topic) {
			t.Errorf("LookupKafkaKey(%v, %q) = %+v, %v", tc.topic, tc.key, k, ok)
		}
	}
}

// TestKafkaLingerMs is Spec 7.9 ("queue.buffering.max.ms / linger.ms: 0 to
// 900000", a float in librdkafka): one parser serves CHK-15 and the sink, so
// the two cannot differ (M5 review chk15-linger-float).
func TestKafkaLingerMs(t *testing.T) {
	for _, tc := range []struct {
		v    string
		want time.Duration
		ok   bool
	}{
		{"0", 0, true},
		{"250", 250 * time.Millisecond, true},
		{"0.5", 500 * time.Microsecond, true},
		{"1.25", 1250 * time.Microsecond, true},
		{"900000", 900 * time.Second, true},
		{"900000.0", 900 * time.Second, true},
		{"900000.5", 0, false},
		{"900001", 0, false},
		{"-0.1", 0, false},
		{"-1", 0, false},
		{"+5", 0, false},
		{"1e3", 0, false},
		{"0x10", 0, false},
		{".5", 0, false},
		{"5.", 0, false},
		{" 5", 0, false},
		{"1_000", 0, false},
		{"abc", 0, false},
		{"NaN", 0, false},
		{"Inf", 0, false},
		{"", 0, false},
	} {
		got, ok := KafkaLingerMs(tc.v)
		if ok != tc.ok || got != tc.want {
			t.Errorf("KafkaLingerMs(%q) = %v, %v; want %v, %v", tc.v, got, ok, tc.want, tc.ok)
		}
	}
}

// TestKafkaSecretsPlain: Plain returns the values; the secrets never print.
func TestKafkaSecretsPlain(t *testing.T) {
	k := KafkaSecrets{
		Global: map[string]Secret{"sasl.password": NewSecret("pw-value")},
		Topic:  map[string]Secret{"acks": NewSecret("-1")},
	}
	g, tp := k.Plain()
	if g["sasl.password"] != "pw-value" || tp["acks"] != "-1" || len(g) != 1 || len(tp) != 1 {
		t.Fatalf("Plain = %v, %v", g, tp)
	}
	if s := strings.Join([]string{k.Global["sasl.password"].String()}, ""); strings.Contains(s, "pw-value") {
		t.Fatal("a Kafka secret prints its value")
	}
}

// TestMergeConfidenceDatasourcesFixed is UT-01 for Spec 5.4.1 (M5 Q-95): no
// renovateConfig layer can set mergeConfidenceDatasources.
func TestMergeConfidenceDatasourcesFixed(t *testing.T) {
	f := newFixture(RoleCheck, minimalYAML+"tenants: [{id: t, orgs: [o], renovateConfig: {mergeConfidenceDatasources: [npm]}}]\n")
	_, problems := f.load()
	for _, p := range problems {
		if !p.Warning && strings.Contains(p.Path, "tenants[0].renovateConfig") && strings.Contains(p.Path+p.Message, "mergeConfidenceDatasources") {
			return
		}
	}
	t.Fatalf("mergeConfidenceDatasources in a layer is not refused: %v", problems)
}
