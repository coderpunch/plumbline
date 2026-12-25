package config

import "strings"

// KafkaKey is one key of the two Kafka maps of Spec 7.9 (events.kafka.
// producerGlobalConfig and events.kafka.topicConfig). One table serves the
// configuration check CHK-15 and the option map of the kafka sink, so the
// two cannot disagree (Design choice: M5 Q-6).
type KafkaKey struct {
	// Name is the librdkafka key; Alias is its librdkafka alias ("" none).
	Name, Alias string
	// Topic marks a key of events.kafka.topicConfig; else the key is a key
	// of events.kafka.producerGlobalConfig.
	Topic bool
	// Secret marks a key whose value must be a file:// value, because the
	// ConfigMap is not secret (Spec 7.9, Spec 9.2).
	Secret bool
	// Location marks a path key (ssl.*.location): a plain absolute path
	// only; file:// and base64:// are refused (Design choice: M5 Q-48).
	Location bool
}

// KafkaKeys is the key table of Spec 7.9 ("Global key" and "Topic key"),
// in the order of the spec. compression.codec is in both maps; the topic
// form also takes the value inherit.
var KafkaKeys = []KafkaKey{
	{Name: "metadata.broker.list", Alias: "bootstrap.servers"},
	{Name: "client.id"},
	{Name: "security.protocol"},
	{Name: "sasl.mechanisms", Alias: "sasl.mechanism"},
	{Name: "sasl.username"},
	{Name: "sasl.password", Secret: true},
	{Name: "ssl.ca.location", Location: true},
	{Name: "ssl.certificate.location", Location: true},
	{Name: "ssl.key.location", Location: true},
	{Name: "ssl.key.password", Secret: true},
	{Name: "compression.codec", Alias: "compression.type"},
	{Name: "enable.idempotence"},
	{Name: "queue.buffering.max.ms", Alias: "linger.ms"},
	{Name: "request.required.acks", Alias: "acks", Topic: true},
	{Name: "message.timeout.ms", Alias: "delivery.timeout.ms", Topic: true},
	{Name: "compression.codec", Alias: "compression.type", Topic: true},
}

// LookupKafkaKey returns the entry of KafkaKeys for a key or an alias of
// one map (topic false: producerGlobalConfig).
func LookupKafkaKey(topic bool, key string) (KafkaKey, bool) {
	for _, k := range KafkaKeys {
		if k.Topic == topic && (k.Name == key || (k.Alias != "" && k.Alias == key)) {
			return k, true
		}
	}
	return KafkaKey{}, false
}

// KafkaSecrets holds the resolved values of the two Kafka maps of the api
// role (Spec 7.9: file:// and base64:// values, M5 Q-48, Q-50): the key of
// the map (as written) to its value after the resolution. A plain value is
// kept as it is; a ssl.*.location value is its plain path. The values print
// as "[redacted]". CHK-03 fills it in the api role when events.sinks has
// kafka.
type KafkaSecrets struct {
	Global, Topic map[string]Secret
	// secret marks the values that are secrets ("g:<key>" or "t:<key>"):
	// each value given as file:// or base64://, and each value of a secret
	// key (Spec 10.6 rule 5).
	secret map[string]bool
}

// SecretValues returns the values that the role redacts in its log (Spec
// 10.6 rule 5): each value given as file:// or base64://, and the value of
// each secret key, sorted.
func (k KafkaSecrets) SecretValues() []Secret {
	var out []Secret
	for _, id := range sortedKeys(k.secret) {
		m := k.Global
		if strings.HasPrefix(id, "t:") {
			m = k.Topic
		}
		if v, ok := m[id[2:]]; ok && !v.IsZero() {
			out = append(out, v)
		}
	}
	return out
}

// Plain returns the values as plain strings, for the franz-go options only.
// A caller never logs them.
func (k KafkaSecrets) Plain() (global, topic map[string]string) {
	plain := func(m map[string]Secret) map[string]string {
		out := make(map[string]string, len(m))
		for key, v := range m {
			out[key] = v.Value()
		}
		return out
	}
	return plain(k.Global), plain(k.Topic)
}
