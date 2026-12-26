package config

import (
	"encoding/base64"
	"fmt"
	"math"
	"net"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The event checks of Spec 9.8 CHK-15 and the resolution of the Kafka map
// values of Spec 7.9 (EE-197). Design choice: M5 Q-47, Q-48, Q-50, Q-51,
// Q-61, Q-62 (Spec 7.9 "Kafka option rules", ADR-039).

// The two value forms of the Kafka maps besides a plain value (Spec 7.9).
const (
	kafkaFilePrefix   = "file://"
	kafkaBase64Prefix = "base64://"
)

// The paths of the two Kafka maps.
const (
	kafkaGlobalPath = "events.kafka.producerGlobalConfig"
	kafkaTopicPath  = "events.kafka.topicConfig"
)

// kafkaMap is one of the two Kafka maps with its path.
type kafkaMap struct {
	path  string
	topic bool
	m     map[string]string
}

func kafkaMaps(k EventsKafka) []kafkaMap {
	return []kafkaMap{
		{kafkaGlobalPath, false, k.ProducerGlobalConfig},
		{kafkaTopicPath, true, k.TopicConfig},
	}
}

// KafkaFilePaths returns the files that the api role reads for the two
// Kafka maps (Spec 7.9, Spec 9.3 "Kafka files"): the absolute path of each
// file:// value and each plain absolute path of a ssl.*.location key,
// sorted and without a duplicate. Spec 10.6 rule 4 lists them as secret
// files of the role.
func (k EventsKafka) KafkaFilePaths() []Path {
	seen := map[Path]bool{}
	var out []Path
	for _, km := range kafkaMaps(k) {
		for _, name := range sortedKeys(km.m) {
			key, ok := LookupKafkaKey(km.topic, name)
			if !ok {
				continue
			}
			v := km.m[name]
			var p string
			switch {
			case key.Location && path.IsAbs(v):
				p = v
			case !key.Location && strings.HasPrefix(v, kafkaFilePrefix):
				p = strings.TrimPrefix(v, kafkaFilePrefix)
				if !path.IsAbs(p) {
					continue
				}
			default:
				continue
			}
			if !seen[Path(p)] {
				seen[Path(p)] = true
				out = append(out, Path(p))
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// decodeKafkaBase64 decodes the data of a base64:// value: the standard
// alphabet, with or without padding (Design choice: EE reads the value with
// Node.js Buffer.from(data, "base64"), which takes both). An empty result is
// refused, as an empty file (Spec 9.3).
func decodeKafkaBase64(data string) (string, string) {
	b, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		b, err = base64.RawStdEncoding.DecodeString(data)
	}
	if err != nil {
		return "", "the base64:// value does not decode (Spec 7.9)"
	}
	if len(b) == 0 {
		return "", "the base64:// value is empty (Spec 9.3)"
	}
	return string(b), ""
}

// resolveKafkaMaps fills Secrets.Kafka in the api role (Spec 7.9, EE-197;
// M5 CFG-3): a plain value as it is, a base64:// value decoded, a file://
// value the content of the file that CHK-03 read once (one final line
// break removed, an empty file refused, Spec 9.3). A location key keeps its
// plain path; the sink reads the file. A value of a bad form, and a value
// that the decoder refused (failed, by key path), is left out: CHK-15 or
// the decoder reports it, and the load fails.
func resolveKafkaMaps(k EventsKafka, files map[string]string, failed map[string]bool) KafkaSecrets {
	out := KafkaSecrets{Global: map[string]Secret{}, Topic: map[string]Secret{}, secret: map[string]bool{}}
	for _, km := range kafkaMaps(k) {
		dst, prefix := out.Global, "g:"
		if km.topic {
			dst, prefix = out.Topic, "t:"
		}
		for _, name := range sortedKeys(km.m) {
			key, ok := LookupKafkaKey(km.topic, name)
			if !ok || failed[km.path+"."+name] {
				continue
			}
			v := km.m[name]
			switch {
			case key.Location:
				if strings.HasPrefix(v, kafkaFilePrefix) || strings.HasPrefix(v, kafkaBase64Prefix) {
					continue
				}
				dst[name] = NewSecret(v)
			case strings.HasPrefix(v, kafkaFilePrefix):
				content, read := files[strings.TrimPrefix(v, kafkaFilePrefix)]
				if !read {
					continue
				}
				dst[name] = NewSecret(content)
				out.secret[prefix+name] = true
			case strings.HasPrefix(v, kafkaBase64Prefix):
				decoded, msg := decodeKafkaBase64(strings.TrimPrefix(v, kafkaBase64Prefix))
				if msg != "" {
					continue
				}
				dst[name] = NewSecret(decoded)
				out.secret[prefix+name] = true
			default:
				dst[name] = NewSecret(v)
				if key.Secret {
					out.secret[prefix+name] = true
				}
			}
		}
	}
	return out
}

// The accepted values of Spec 7.9 ("Global key" and "Topic key" tables).
// Design choice: the values compare exactly, as the tables write them; the
// sink then reads only these spellings.
var (
	kafkaProtocols    = []string{"plaintext", "ssl", "sasl_plaintext", "sasl_ssl"}
	kafkaMechanisms   = []string{"PLAIN", "SCRAM-SHA-256", "SCRAM-SHA-512"}
	kafkaCompressions = []string{"none", "gzip", "snappy", "lz4", "zstd"}
	kafkaAcks         = []string{"-1", "0", "1"}
	kafkaIntRe        = regexp.MustCompile(`^[0-9]{1,10}$`)
	// kafkaLingerRe is the form of queue.buffering.max.ms: a decimal
	// number. Design choice: no sign, exponent, hexadecimal form or
	// missing digit around the point (M5 review chk15-linger-float).
	kafkaLingerRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
)

// KafkaLingerMaxMs is the upper bound of queue.buffering.max.ms (alias
// linger.ms) in Spec 7.9.
const KafkaLingerMaxMs = 900000

// KafkaLingerMs parses the value of queue.buffering.max.ms (alias
// linger.ms): a decimal number of milliseconds from 0 to 900000, fractions
// included, because librdkafka types the key as a float (Spec 7.9). The
// check of CHK-15 and the option map of the sink both use it, so the two
// cannot differ (M5 review chk15-linger-float).
func KafkaLingerMs(v string) (time.Duration, bool) {
	if !kafkaLingerRe.MatchString(v) {
		return 0, false
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > KafkaLingerMaxMs {
		return 0, false
	}
	return time.Duration(f * float64(time.Millisecond)), true
}

// kafkaValueProblem checks a resolved value against the accepted values of
// Spec 7.9. It returns "" or the reason; the reason never holds the value.
func kafkaValueProblem(k KafkaKey, v string) string {
	if v == "" {
		// Design choice: an empty value sets nothing in librdkafka; the
		// check refuses it, as an empty file (Spec 9.3).
		return "the value is empty"
	}
	oneOf := func(values []string) string {
		if contains(values, v) {
			return ""
		}
		return "must be one of " + strings.Join(values, ", ") + " (Spec 7.9)"
	}
	intRange := func(lo, hi int64) string {
		n, err := strconv.ParseInt(v, 10, 64)
		if !kafkaIntRe.MatchString(v) || err != nil || n < lo || n > hi {
			return fmt.Sprintf("must be an integer from %d to %d (Spec 7.9)", lo, hi)
		}
		return ""
	}
	switch k.Name {
	case "metadata.broker.list":
		if _, ok := KafkaBrokers(v); !ok {
			return "must be a comma-separated list of host or host:port (Spec 7.9)"
		}
	case "security.protocol":
		return oneOf(kafkaProtocols)
	case "sasl.mechanisms":
		return oneOf(kafkaMechanisms)
	case "compression.codec":
		if k.Topic {
			return oneOf(append(append([]string{}, kafkaCompressions...), "inherit"))
		}
		return oneOf(kafkaCompressions)
	case "enable.idempotence":
		return oneOf([]string{"true", "false"})
	case "queue.buffering.max.ms":
		if _, ok := KafkaLingerMs(v); !ok {
			return fmt.Sprintf("must be a number from 0 to %d (Spec 7.9)", KafkaLingerMaxMs)
		}
	case "request.required.acks":
		return oneOf(kafkaAcks)
	case "message.timeout.ms":
		return intRange(0, 2147483647)
	}
	return ""
}

// kafkaEntry is the state of one key of a map after the form check.
type kafkaEntry struct {
	key   KafkaKey
	set   bool   // the key or its alias is in the map
	value string // the resolved value, when known
	known bool   // false: a file:// value that the role did not read, or a bad form
	bad   bool   // the value has its own problem line (or the decoder refused it)
}

// CHK-15: events.sinks with kafka needs metadata.broker.list or its alias
// bootstrap.servers. Each key of the two Kafka maps is in the table of
// Spec 7.9 (KafkaKeys, M5 Q-6). With http, it needs events.http.url and the
// key file. Each bad value of the two Kafka maps gives one problem line that
// names the key, never the value (Spec 9.8 CHK-15, M5 Q-47, Q-48, Q-51). The
// value none of events.sinks is refused with its own line (Q-61).
//
// A value that the decoder refused keeps the decoder line alone (UT-01):
// an entry of a Kafka map or of events.sinks, a Kafka map or a parent of it
// (for example the EE form of the map as one JSON string, which Spec 9.4
// C.12 does not accept: the broker list is then unknown, not missing),
// events.http.url and events.http.hmacSecretFile, which keep their
// defaults. (M5 review chk15-failed-map.)
func chk15(in *checkInput) []Problem {
	var out []Problem
	e := in.cfg.Events
	seen := map[string]bool{}
	for i, s := range e.Sinks {
		p := fmt.Sprintf("events.sinks[%d]", i)
		switch {
		case in.refused(p):
			continue
		case s == "none":
			out = append(out, problem(p, `"none" is the empty list: write [] (or an empty PLUMBLINE_EVENTS_SINKS) for no sink (Spec 7.9)`))
			continue
		case s != "log" && s != "http" && s != "kafka":
			out = append(out, problem(p, "must be one of log, http, kafka, got %q", s))
			continue
		case seen[s]:
			out = append(out, problem(p, "duplicate sink %q", s))
		}
		seen[s] = true
	}
	entries := map[string]*kafkaEntry{} // "g:<name>" or "t:<name>" by the key name
	for _, km := range kafkaMaps(e.Kafka) {
		prefix := "g:"
		if km.topic {
			prefix = "t:"
		}
		resolved := in.cfg.Secrets.Kafka.Global
		if km.topic {
			resolved = in.cfg.Secrets.Kafka.Topic
		}
		for _, name := range sortedKeys(km.m) {
			p := km.path + "." + name
			key, ok := LookupKafkaKey(km.topic, name)
			if !ok {
				out = append(out, problem(p, "the key is not a mapped librdkafka key (EE-194)"))
				continue
			}
			if prev, dup := entries[prefix+key.Name]; dup && prev.set {
				out = append(out, problem(p, "the key %s and its alias %s are both set; set one (Spec 7.9)", key.Name, key.Alias))
				continue
			}
			ent := &kafkaEntry{key: key, set: true}
			entries[prefix+key.Name] = ent
			if in.failed[p] {
				// The decoder refused the value (for example an unquoted
				// number) with its own line; the entry counts as set with
				// an unknown value, and CHK-15 adds no second line.
				ent.bad = true
				continue
			}
			if msg := kafkaFormProblem(key, km.m[name]); msg != "" {
				out = append(out, problem(p, "%s", msg))
				ent.bad = true
				continue
			}
			v := km.m[name]
			switch {
			case key.Location:
				// A path; CHK-03 reads it in the api role.
				continue
			case strings.HasPrefix(v, kafkaFilePrefix):
				if s, read := resolved[name]; read {
					ent.value, ent.known = s.Value(), true
				}
			case strings.HasPrefix(v, kafkaBase64Prefix):
				ent.value, _ = decodeKafkaBase64(strings.TrimPrefix(v, kafkaBase64Prefix))
				ent.known = true
			default:
				ent.value, ent.known = v, true
			}
			if ent.known {
				if msg := kafkaValueProblem(key, ent.value); msg != "" {
					out = append(out, problem(p, "%s", msg))
					ent.known, ent.bad = false, true
				}
			}
		}
	}
	out = append(out, kafkaCombinations(entries)...)
	if seen["kafka"] && entries["g:metadata.broker.list"] == nil && !in.refused(kafkaGlobalPath) {
		out = append(out, problem(kafkaGlobalPath, "the sink kafka needs metadata.broker.list or bootstrap.servers"))
	}
	if seen["http"] {
		// The url type check of Spec 9.2 refuses a URL without https://
		// (with the same dev-mode exception); no second line here (UT-01).
		if e.HTTP.URL == "" && !in.refused("events.http.url") {
			out = append(out, problem("events.http.url", "the sink http needs a URL"))
		}
		keyFile := string(e.HTTP.HMACSecretFile)
		s, read := in.files[keyFile]
		switch {
		case in.refused("events.http.hmacSecretFile"):
			// The key has its line already; after a refusal of the
			// decoder, the default path is not the file of the operator.
		case keyFile == "":
			out = append(out, problem("events.http.hmacSecretFile", "the sink http needs the key file"))
		case read && len(s) < 32:
			out = append(out, problem("events.http.hmacSecretFile", "has %d bytes; the key needs 32 bytes or more (Spec 9.3)", len(s)))
		}
	}
	return out
}

// kafkaFormProblem checks the form of one value (Spec 7.9, Spec 9.8 CHK-15):
// a location key takes a plain absolute path; a secret key takes file://; a
// file:// value has an absolute path; a base64:// value decodes.
func kafkaFormProblem(k KafkaKey, v string) string {
	isFile := strings.HasPrefix(v, kafkaFilePrefix)
	isBase64 := strings.HasPrefix(v, kafkaBase64Prefix)
	switch {
	case k.Location && (isFile || isBase64):
		return "a ssl.*.location key takes a plain absolute path; file:// and base64:// are refused here (Spec 7.9)"
	case k.Location && !path.IsAbs(v):
		return "must be a plain absolute path (Spec 7.9)"
	case k.Secret && !isFile:
		return "must be a file:// value, because the ConfigMap is not secret"
	case isFile && !path.IsAbs(strings.TrimPrefix(v, kafkaFilePrefix)):
		return "the file:// value needs an absolute path (Spec 7.9)"
	case isBase64:
		_, msg := decodeKafkaBase64(strings.TrimPrefix(v, kafkaBase64Prefix))
		return msg
	}
	return ""
}

// kafkaCombinations checks the rules across keys of Spec 9.8 CHK-15. A key
// whose value is not known (a file:// value in the check mode) takes part
// only as "set". An absent security.protocol is plaintext, and an absent
// acks is -1, the librdkafka defaults (Spec 7.9 "Defaults").
func kafkaCombinations(entries map[string]*kafkaEntry) []Problem {
	var out []Problem
	get := func(id string) *kafkaEntry {
		if e := entries[id]; e != nil {
			return e
		}
		return &kafkaEntry{}
	}
	proto := get("g:security.protocol")
	if proto.set && !proto.known {
		// A bad or unknown protocol: no rule across keys can apply.
		return checkIdempotence(get, out)
	}
	protocol := "plaintext"
	if proto.set {
		protocol = proto.value
	}
	protoPath := kafkaGlobalPath + ".security.protocol"
	sasl := []string{"sasl.mechanisms", "sasl.username", "sasl.password"}
	if strings.HasPrefix(protocol, "sasl_") {
		var missing []string
		for _, k := range sasl {
			if !get("g:" + k).set {
				missing = append(missing, k)
			}
		}
		if len(missing) > 0 {
			out = append(out, problem(protoPath, "the protocol %s needs %s (Spec 7.9)", protocol, strings.Join(missing, ", ")))
		}
	} else {
		var set []string
		for _, k := range sasl {
			if get("g:" + k).set {
				set = append(set, k)
			}
		}
		if len(set) > 0 {
			out = append(out, problem(protoPath, "the SASL keys %s need a sasl_* protocol; the protocol is %s (Spec 7.9)", strings.Join(set, ", "), protocol))
		}
	}
	// Spec 9.8 CHK-15: ssl.* keys with security.protocol plaintext (also
	// when the key is absent, the librdkafka default) are refused. With
	// sasl_plaintext librdkafka ignores them, and so does the sink (EE-197;
	// M5 review chk15-sasl-plaintext-ssl); the pair rules hold only with
	// the protocol ssl or sasl_ssl.
	switch protocol {
	case "plaintext":
		var set []string
		for _, k := range []string{"ssl.ca.location", "ssl.certificate.location", "ssl.key.location", "ssl.key.password"} {
			if get("g:" + k).set {
				set = append(set, k)
			}
		}
		if len(set) > 0 {
			out = append(out, problem(protoPath, "the ssl.* keys %s need the protocol ssl or sasl_ssl; the protocol is %s (Spec 7.9)", strings.Join(set, ", "), protocol))
		}
	case "ssl", "sasl_ssl":
		out = append(out, kafkaKeyPairs(get)...)
	}
	return checkIdempotence(get, out)
}

// kafkaKeyPairs: with a TLS protocol, ssl.certificate.location and
// ssl.key.location are set together, and ssl.key.password needs
// ssl.key.location; the sink refuses these cases at the start, because a
// certificate without its key gives no client certificate (Spec 7.9 "Kafka
// option rules"). A key with its own problem line takes no part.
//
// Design choice: M5 review kafka-crosschecks-chk15 (the check and the
// option map of the sink refuse the same cases).
func kafkaKeyPairs(get func(string) *kafkaEntry) []Problem {
	var out []Problem
	usable := func(k string) bool { e := get("g:" + k); return e.set && !e.bad }
	absent := func(k string) bool { return !get("g:" + k).set }
	const cert, key, pass = "ssl.certificate.location", "ssl.key.location", "ssl.key.password"
	switch {
	case usable(cert) && absent(key):
		out = append(out, problem(kafkaGlobalPath+"."+cert, "needs %s; the two keys are set together (Spec 7.9)", key))
	case usable(key) && absent(cert):
		out = append(out, problem(kafkaGlobalPath+"."+key, "needs %s; the two keys are set together (Spec 7.9)", cert))
	}
	if usable(pass) && absent(key) {
		out = append(out, problem(kafkaGlobalPath+"."+pass, "needs %s (Spec 7.9)", key))
	}
	return out
}

// checkIdempotence: enable.idempotence: true with acks other than -1 stops
// the start; the problem names both keys (Spec 7.9 "Defaults", M5 Q-47).
func checkIdempotence(get func(string) *kafkaEntry, out []Problem) []Problem {
	idem, acks := get("g:enable.idempotence"), get("t:request.required.acks")
	if idem.known && idem.value == "true" && acks.known && acks.value != "-1" {
		out = append(out, problem(kafkaGlobalPath+".enable.idempotence",
			"true needs %s.request.required.acks -1 (or acks absent); both keys conflict (Spec 7.9)", kafkaTopicPath))
	}
	return out
}

// warnEventStreams gives the load warning of Spec 9.8 and Spec 7.9: a
// configuration in which no stream reaches a configured sink (M5 Q-62). The
// typed stream reaches every sink when events.typed is true; the raw stream
// reaches only kafka (Spec 7.9 "Sinks").
func (l *loader) warnEventStreams() {
	e := l.cfg.Events
	if len(e.Sinks) == 0 || e.Typed {
		return
	}
	if e.RawStream && contains(e.Sinks, "kafka") {
		return
	}
	l.warn("events.sinks", "no stream reaches the configured sinks: events.typed is false, and the raw stream reaches only the sink kafka (Spec 7.9)")
}

// KafkaDefaultPort is the port of a Kafka broker without a port: the
// librdkafka default that EE uses (Spec 7.9, Spec 10.9.4).
const KafkaDefaultPort = "9092"

// KafkaBrokers splits the value of metadata.broker.list (alias
// bootstrap.servers): a comma-separated list of host or host:port, with
// spaces around an entry removed. An entry without a port gets
// KafkaDefaultPort, as in librdkafka (Spec 7.9). An IPv6 address needs its
// brackets. The check of CHK-15 and the option map of the sink both use it,
// so the two cannot differ.
func KafkaBrokers(v string) ([]string, bool) {
	var out []string
	for _, b := range strings.Split(v, ",") {
		b = strings.TrimSpace(b)
		if b == "" {
			return nil, false
		}
		if _, _, err := net.SplitHostPort(b); err != nil {
			switch {
			case !strings.Contains(b, ":"):
				b = net.JoinHostPort(b, KafkaDefaultPort)
			case strings.HasPrefix(b, "[") && strings.HasSuffix(b, "]"):
				b = net.JoinHostPort(b[1:len(b)-1], KafkaDefaultPort)
			}
		}
		if checkHostPort(b) != "" {
			return nil, false
		}
		out = append(out, b)
	}
	return out, len(out) > 0
}
