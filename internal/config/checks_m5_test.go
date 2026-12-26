package config

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// kafkaFixture is an api role with the sink kafka and the given lines under
// producerGlobalConfig (each line indented by 6 spaces) and topicConfig.
func kafkaFixture(role Role, global, topic string) *fixture {
	y := minimalYAML + "events:\n  sinks: [kafka]\n  kafka:\n    producerGlobalConfig:\n"
	if !strings.Contains(global, "metadata.broker.list:") && !strings.Contains(global, "bootstrap.servers:") {
		y += "      metadata.broker.list: kafka.events.svc:9092\n"
	}
	y += global
	if topic != "" {
		y += "    topicConfig:\n" + topic
	}
	return newFixture(role, y)
}

// wantNoValue fails when a problem line holds the secret or bad value
// (Spec 9.8 CHK-15, CHK-16: "names the key, never the value").
func wantNoValue(t *testing.T, f *fixture, value string) {
	t.Helper()
	_, problems := f.load()
	for _, p := range problems {
		if strings.Contains(p.Message, value) {
			t.Errorf("a problem line shows the value %q: %v", value, p)
		}
	}
}

const saslSSL = "      security.protocol: sasl_ssl\n      sasl.mechanisms: PLAIN\n      sasl.username: plumbline\n      sasl.password: file:///run/kafka/password\n"

// TestCHK15Values is UT-01 for Spec 9.8 CHK-15 (M5 Q-47, Q-48, Q-51, Q-61):
// each bad value of the two Kafka maps gives one problem line that names the
// key and never the value.
func TestCHK15Values(t *testing.T) {
	g := kafkaGlobalPath + "."
	tp := kafkaTopicPath + "."
	b64 := func(s string) string { return "base64://" + base64.StdEncoding.EncodeToString([]byte(s)) }
	for _, tc := range []struct {
		name, global, topic, path, text, value string
	}{
		{"protocol enum", "      security.protocol: tls-maybe\n", "", g + "security.protocol", "plaintext, ssl, sasl_plaintext, sasl_ssl", "tls-maybe"},
		{"protocol case", "      security.protocol: SASL_SSL\n", "", g + "security.protocol", "must be one of", "SASL_SSL"},
		{"mechanism enum", strings.Replace(saslSSL, "PLAIN", "GSSAPI", 1), "", g + "sasl.mechanisms", "SCRAM-SHA-512", "GSSAPI"},
		{"global compression", "      compression.codec: brotli-x\n", "", g + "compression.codec", "none, gzip, snappy, lz4, zstd", "brotli-x"},
		{"global inherit", "      compression.type: inherit\n", "", g + "compression.type", "must be one of", "inherit"},
		{"idempotence bool", "      enable.idempotence: yes-please\n", "", g + "enable.idempotence", "true, false", "yes-please"},
		{"linger range", "      linger.ms: \"900001\"\n", "", g + "linger.ms", "from 0 to 900000", "900001"},
		{"linger negative", "      queue.buffering.max.ms: \"-5\"\n", "", g + "queue.buffering.max.ms", "from 0 to 900000", "-5"},
		// Spec 7.9: the range is that of librdkafka, which types the key as a
		// float; the check and the sink share config.KafkaLingerMs (M5 review
		// chk15-linger-float).
		{"linger fraction range", "      queue.buffering.max.ms: \"900000.5\"\n", "", g + "queue.buffering.max.ms", "a number from 0 to 900000", "900000.5"},
		{"linger negative fraction", "      linger.ms: \"-0.1\"\n", "", g + "linger.ms", "a number from 0 to 900000", "-0.1"},
		{"linger text", "      linger.ms: \"abc-linger\"\n", "", g + "linger.ms", "a number from 0 to 900000", "abc-linger"},
		{"linger NaN", "      linger.ms: \"NaN\"\n", "", g + "linger.ms", "a number from 0 to 900000", "NaN"},
		{"linger exponent", "      linger.ms: \"1e3\"\n", "", g + "linger.ms", "a number from 0 to 900000", "1e3"},
		{"acks enum", "", "      acks: all\n", tp + "acks", "-1, 0, 1", "all"},
		{"acks range", "", "      request.required.acks: \"2\"\n", tp + "request.required.acks", "-1, 0, 1", "\"2\""},
		{"timeout range", "", "      message.timeout.ms: \"2147483648\"\n", tp + "message.timeout.ms", "from 0 to 2147483647", "2147483648"},
		{"topic compression", "", "      compression.codec: brotli-x\n", tp + "compression.codec", "inherit", "brotli-x"},
		{"empty value", "      client.id: \"\"\n", "", g + "client.id", "empty", ""},
		{"alias and key", "      bootstrap.servers: other.events.svc:9092\n      metadata.broker.list: kafka.events.svc:9092\n", "", g + "metadata.broker.list", "both set", "other.events.svc"},
		{"file relative", "      client.id: file://run/client-id\n", "", g + "client.id", "absolute path", "run/client-id"},
		{"base64 invalid", "      client.id: base64://%%%not-base64\n", "", g + "client.id", "does not decode", "not-base64"},
		{"base64 empty", "      client.id: base64://\n", "", g + "client.id", "empty", ""},
		{"base64 decoded value", "      security.protocol: " + b64("tls-maybe") + "\n", "", g + "security.protocol", "must be one of", "tls-maybe"},
		{"location file form", "      security.protocol: ssl\n      ssl.ca.location: file:///etc/kafka/ca.pem\n", "", g + "ssl.ca.location", "plain absolute path", "/etc/kafka/ca.pem"},
		{"location base64 form", "      security.protocol: ssl\n      ssl.certificate.location: " + b64("PEM") + "\n", "", g + "ssl.certificate.location", "plain absolute path", "UEVN"},
		{"location relative", "      security.protocol: ssl\n      ssl.key.location: kafka/key.pem\n", "", g + "ssl.key.location", "plain absolute path", "kafka/key.pem"},
		{"key password literal", "      security.protocol: ssl\n      ssl.key.password: hunter2-pass\n", "", g + "ssl.key.password", "file://", "hunter2-pass"},
		{"sasl missing", "      security.protocol: sasl_ssl\n      sasl.mechanisms: PLAIN\n", "", g + "security.protocol", "needs sasl.username, sasl.password", ""},
		{"sasl without protocol", "      sasl.username: plumbline\n", "", g + "security.protocol", "need a sasl_* protocol", ""},
		{"ssl with plaintext", "      security.protocol: plaintext\n      ssl.ca.location: /etc/kafka/ca.pem\n", "", g + "security.protocol", "ssl.ca.location need the protocol ssl or sasl_ssl", ""},
		{"ssl without protocol", "      ssl.ca.location: /etc/kafka/ca.pem\n", "", g + "security.protocol", "need the protocol ssl or sasl_ssl", ""},
		{"idempotence acks", "      enable.idempotence: \"true\"\n", "      acks: \"1\"\n", g + "enable.idempotence", "request.required.acks", ""},
		// The pair rules of the sink (Spec 7.9 "Kafka option rules"; M5 review kafka-crosschecks-chk15).
		{"certificate without key", "      security.protocol: ssl\n      ssl.certificate.location: /etc/kafka/c.pem\n", "", g + "ssl.certificate.location", "needs ssl.key.location", "/etc/kafka/c.pem"},
		{"key without certificate", "      security.protocol: sasl_ssl\n      sasl.mechanisms: PLAIN\n      sasl.username: u\n      sasl.password: file:///run/kafka/p\n      ssl.key.location: /etc/kafka/k.pem\n", "", g + "ssl.key.location", "needs ssl.certificate.location", "/etc/kafka/k.pem"},
		{"key password without key", "      security.protocol: ssl\n      ssl.key.password: file:///run/kafka/kp\n", "", g + "ssl.key.password", "needs ssl.key.location", "/run/kafka/kp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := kafkaFixture(RoleCheck, tc.global, tc.topic)
			f.wantOneProblem(t, tc.path, "CHK-15: ", tc.text)
			if tc.value != "" {
				wantNoValue(t, f, tc.value)
			}
		})
	}
	// An unquoted scalar in a Kafka map: the decoder refuses it with one
	// line that names the key and says to quote the value, never the value;
	// CHK-15 adds no second line for the same entry (Spec 9.8 CHK-15).
	for _, tc := range []struct{ name, global, topic, path, value string }{
		{"unquoted number", "      linger.ms: 5731\n", "", g + "linger.ms", "5731"},
		{"unquoted bool", "      enable.idempotence: true\n", "", g + "enable.idempotence", "true"},
		{"unquoted topic number", "", "      message.timeout.ms: 98765\n", tp + "message.timeout.ms", "98765"},
		{"unquoted secret", saslSSL[:strings.Index(saslSSL, "      sasl.password")] + "      sasl.password: 81726354\n", "", g + "sasl.password", "81726354"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := kafkaFixture(RoleCheck, tc.global, tc.topic)
			f.wantOneProblem(t, tc.path, "quote the value")
			if tc.value != "true" {
				wantNoValue(t, f, tc.value)
			}
		})
	}
	// Two unquoted values give two lines, one for each key.
	_, problems := kafkaFixture(RoleCheck, "      linger.ms: 5\n      enable.idempotence: true\n", "").load()
	var lines []string
	for _, p := range problems {
		if !p.Warning {
			lines = append(lines, p.String())
		}
	}
	if len(lines) != 2 {
		t.Errorf("two unquoted values: want 2 problem lines, got %d: %q", len(lines), lines)
	}
	// The passing forms of each rule (UT-01 good cases).
	for _, tc := range []struct{ name, global, topic string }{
		{"broker list", "      bootstrap.servers: a.events.svc:9092, 10.0.0.7:9093\n", ""},
		// Spec 7.9: a broker without a port has the port 9092 (librdkafka).
		{"broker without a port", "      bootstrap.servers: a.events.svc, 10.0.0.7\n", ""},
		{"sasl_ssl", saslSSL + "      ssl.ca.location: /etc/kafka/ca.pem\n", ""},
		{"ssl mTLS", "      security.protocol: ssl\n      ssl.certificate.location: /etc/kafka/c.pem\n      ssl.key.location: /etc/kafka/k.pem\n      ssl.key.password: file:///run/kafka/kp\n", ""},
		{"base64 protocol", "      security.protocol: " + b64("ssl") + "\n", ""},
		// Spec 9.8 CHK-15 refuses ssl.* keys with plaintext only; with
		// sasl_plaintext librdkafka ignores them, as EE (EE-197; M5 review
		// chk15-sasl-plaintext-ssl). The pair rules hold only with TLS.
		{"sasl_plaintext with ssl.ca.location", strings.Replace(saslSSL, "sasl_ssl", "sasl_plaintext", 1) + "      ssl.ca.location: /etc/kafka/ca.pem\n", ""},
		{"sasl_plaintext with a certificate alone", strings.Replace(saslSSL, "sasl_ssl", "sasl_plaintext", 1) + "      ssl.certificate.location: /etc/kafka/c.pem\n", ""},
		{"linger fraction", "      queue.buffering.max.ms: \"1.25\"\n", ""},
		{"linger.ms 0.5", "      linger.ms: \"0.5\"\n", ""},
		{"linger maximum", "      linger.ms: \"900000.0\"\n", ""},
		{"numbers", "      linger.ms: \"0\"\n      compression.type: zstd\n      enable.idempotence: \"true\"\n", "      acks: \"-1\"\n      message.timeout.ms: \"0\"\n      compression.codec: inherit\n"},
		{"idempotence with acks absent", "      enable.idempotence: \"true\"\n", ""},
		{"idempotence false with acks 1", "      enable.idempotence: \"false\"\n", "      request.required.acks: \"1\"\n"},
	} {
		t.Run("pass "+tc.name, func(t *testing.T) {
			kafkaFixture(RoleCheck, tc.global, tc.topic).mustLoad(t)
		})
	}
}

// TestCHK15RefusedValue is UT-01 (Spec 13.2: "Each rule CHK-01 to CHK-26 ...
// must refuse its bad case with one problem line") for Spec 9.8 CHK-15: when
// the decoder refuses a value that a rule of CHK-15 reads, or a parent of
// it, the value keeps its default and the decoder line stands alone. The EE
// form of a Kafka map as one JSON string is refused (Spec 9.2, Spec 9.4
// C.12), and the broker list in that string is not "missing". A value that
// the environment sets does not come from the file (Spec 9.1), so a fault of
// that value keeps its own CHK-15 line. (M5 review chk15-failed-map.)
func TestCHK15RefusedValue(t *testing.T) {
	const eeSecret = "ee-literal-password"
	eeJSON := `'{"metadata.broker.list":"k.events.svc:9092","sasl.password":"` + eeSecret + `"}'`
	httpJSON := `'{"url":"https://hooks.example.com/"}'`
	const hmacPath = "/etc/plumbline/secrets/events/http-hmac"
	env := func(name, value string) func(*fixture) {
		return func(f *fixture) { f.env[name] = value }
	}
	for _, tc := range []struct {
		name       string
		role       Role
		yaml       string
		mod        func(*fixture)
		path, text string
	}{
		// The broker list rule: the map, or a parent of it, is refused.
		{"global map as JSON string", RoleCheck, "events: {sinks: [kafka], kafka: {producerGlobalConfig: " + eeJSON + "}}\n", nil, kafkaGlobalPath, "must be a mapping"},
		{"global map as JSON string, role api", RoleAPI, "events: {sinks: [kafka], kafka: {producerGlobalConfig: " + eeJSON + "}}\n", nil, kafkaGlobalPath, "must be a mapping"},
		{"global map as list", RoleCheck, "events: {sinks: [kafka], kafka: {producerGlobalConfig: [\"metadata.broker.list=k.events.svc:9092\"]}}\n", nil, kafkaGlobalPath, "must be a mapping"},
		{"global map null", RoleCheck, "events: {sinks: [kafka], kafka: {producerGlobalConfig: null}}\n", nil, kafkaGlobalPath, "no value"},
		{"kafka as JSON string", RoleCheck, "events: {sinks: [kafka], kafka: " + eeJSON + "}\n", nil, "events.kafka", "must be a mapping"},
		{"events as JSON string, sink kafka from the environment", RoleCheck, "events: " + eeJSON + "\n", env("PLUMBLINE_EVENTS_SINKS", "kafka"), "events", "must be a mapping"},
		// The http rules: the URL and the key file.
		{"http as JSON string", RoleCheck, "events: {sinks: [http], http: " + httpJSON + "}\n", nil, "events.http", "must be a mapping"},
		{"http as JSON string, role api", RoleAPI, "events: {sinks: [http], http: " + httpJSON + "}\n", func(f *fixture) { f.files[hmacPath] = secret40 }, "events.http", "must be a mapping"},
		{"url null", RoleCheck, "events: {sinks: [http], http: {url: null}}\n", nil, "events.http.url", "no value"},
		{"url number", RoleCheck, "events: {sinks: [http], http: {url: 443}}\n", nil, "events.http.url", "quote the value"},
		{"events as JSON string, sink http from the environment", RoleCheck, "events: '{\"sinks\":[\"http\"]}'\n", env("PLUMBLINE_EVENTS_SINKS", "http"), "events", "must be a mapping"},
		// The key file keeps its default path, whose file is not the
		// operator's; its length is not judged.
		{"key file null", RoleAPI, "events: {sinks: [http], http: {url: \"https://hooks.example.com/\", hmacSecretFile: null}}\n", func(f *fixture) { f.files[hmacPath] = "short" }, "events.http.hmacSecretFile", "no value"},
		// An entry of events.sinks.
		{"sink number", RoleCheck, "events: {sinks: [1]}\n", nil, "events.sinks[0]", "quote the value"},
		{"sink null", RoleCheck, "events: {sinks: [log, null]}\n", nil, "events.sinks[1]", "no value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(tc.role, minimalYAML+tc.yaml)
			if tc.mod != nil {
				tc.mod(f)
			}
			f.wantOneProblem(t, tc.path, tc.text)
			wantNoValue(t, f, eeSecret)
		})
	}
	// The environment wins over the file (Spec 9.1): the decoder line of the
	// file and the CHK-15 line of the value of the environment.
	for _, tc := range []struct {
		name, yaml, envName, envValue string
		decoderPath, path, text       string
	}{
		{"sinks", "events: {sinks: [1]}\n", "PLUMBLINE_EVENTS_SINKS", "syslog", "events.sinks[0]", "events.sinks[0]", "must be one of log, http, kafka"},
		{"empty url", "events: {sinks: [http], http: " + httpJSON + "}\n", "PLUMBLINE_EVENTS_HTTP_URL", "", "events.http", "events.http.url", "the sink http needs a URL"},
	} {
		t.Run("environment "+tc.name, func(t *testing.T) {
			f := newFixture(RoleCheck, minimalYAML+tc.yaml)
			f.env[tc.envName] = tc.envValue
			_, problems := f.load()
			var lines []string
			decoder, check := false, false
			for _, p := range problems {
				if p.Warning {
					continue
				}
				lines = append(lines, p.String())
				decoder = decoder || (p.Path == tc.decoderPath && !strings.Contains(p.Message, "CHK-15: "))
				check = check || (p.Path == tc.path && strings.HasPrefix(p.Message, "CHK-15: ") && strings.Contains(p.Message, tc.text))
			}
			if len(lines) != 2 || !decoder || !check {
				t.Errorf("want the decoder line at %s and the CHK-15 line at %s with %q, got %q", tc.decoderPath, tc.path, tc.text, lines)
			}
		})
	}
}

// TestCHK15None is Spec 7.9 and Spec 9.8 CHK-15 (M5 Q-61): the value none of
// events.sinks is refused with one line that says that "none" is the empty
// list; another value names the accepted values; an empty environment value
// is the empty list.
func TestCHK15None(t *testing.T) {
	newFixture(RoleCheck, minimalYAML+"events: {sinks: [none]}\n").wantOneProblem(t, "events.sinks[0]", "CHK-15: ", `"none" is the empty list`)
	newFixture(RoleCheck, minimalYAML+"events: {sinks: [log, syslog]}\n").wantOneProblem(t, "events.sinks[1]", "CHK-15: ", "log, http, kafka")
	env := newFixture(RoleCheck, minimalYAML)
	env.env["PLUMBLINE_EVENTS_SINKS"] = "none"
	env.wantOneProblem(t, "events.sinks[0]", "CHK-15: ", `"none" is the empty list`)
	empty := newFixture(RoleCheck, minimalYAML+"events: {sinks: [log]}\n")
	empty.env["PLUMBLINE_EVENTS_SINKS"] = ""
	opts := empty.options()
	opts.Environ = append(opts.Environ, "PLUMBLINE_EVENTS_SINKS=")
	cfg, problems := LoadWith(configPath, opts)
	if cfg == nil || len(cfg.Events.Sinks) != 0 {
		t.Errorf("an empty environment value: sinks %v, problems %v; want the empty list", cfg, problems)
	}
}

// TestCHK15HTTPDevMode is Spec 9.8 CHK-15: an http:// value of
// events.http.url needs PLUMBLINE_DEV_MODE (one line, the url type rule).
func TestCHK15HTTPDevMode(t *testing.T) {
	y := minimalYAML + "events: {sinks: [http], http: {url: \"http://hooks.example.com/\"}}\n"
	f := with(newFixture(RoleAPI, y), func(f *fixture) { f.files["/etc/plumbline/secrets/events/http-hmac"] = secret40 })
	f.wantOneProblem(t, "events.http.url", "PLUMBLINE_DEV_MODE")
	dev := with(newFixture(RoleAPI, y), func(f *fixture) {
		f.files["/etc/plumbline/secrets/events/http-hmac"] = secret40
		f.env["PLUMBLINE_DEV_MODE"] = "true"
	})
	dev.mustLoad(t)
}

// TestKafkaResolution is UT-15 for Spec 7.9 and Spec 9.3 (M5 CFG-3, C-17):
// the api role resolves the Kafka map values once at start: file:// reads
// the file and removes one final line break, an empty file is refused, a
// relative file:// path and an invalid base64:// value are refused, and
// base64:// is decoded. Each problem line names the key and never the value.
func TestKafkaResolution(t *testing.T) {
	api := func(global, topic string, files map[string]string) *fixture {
		f := kafkaFixture(RoleAPI, global, topic)
		for k, v := range files {
			f.files[k] = v
		}
		return f
	}
	t.Run("resolved", func(t *testing.T) {
		f := api(saslSSL+"      client.id: "+"base64://"+base64.StdEncoding.EncodeToString([]byte("plumbline-b64"))+"\n"+
			"      ssl.ca.location: /etc/kafka/ca.pem\n",
			"      acks: \"-1\"\n", map[string]string{"/run/kafka/password": "pw-from-file\n", "/etc/kafka/ca.pem": "CA PEM\n"})
		cfg := f.mustLoad(t)
		k := cfg.Secrets.Kafka
		g, tp := k.Plain()
		want := map[string]string{
			"metadata.broker.list": "kafka.events.svc:9092", "security.protocol": "sasl_ssl", "sasl.mechanisms": "PLAIN",
			"sasl.username": "plumbline", "sasl.password": "pw-from-file", "client.id": "plumbline-b64",
			"ssl.ca.location": "/etc/kafka/ca.pem",
		}
		if !reflect.DeepEqual(g, want) || !reflect.DeepEqual(tp, map[string]string{"acks": "-1"}) {
			t.Errorf("Plain = %v / %v, want %v", g, tp, want)
		}
		var secrets []string
		for _, s := range k.SecretValues() {
			secrets = append(secrets, s.Value())
		}
		slices.Sort(secrets)
		if !reflect.DeepEqual(secrets, []string{"plumbline-b64", "pw-from-file"}) {
			t.Errorf("SecretValues = %v, want the file:// and base64:// values only", secrets)
		}
		if got := cfg.Events.Kafka.KafkaFilePaths(); !reflect.DeepEqual(got, []Path{"/etc/kafka/ca.pem", "/run/kafka/password"}) {
			t.Errorf("KafkaFilePaths = %v", got)
		}
	})
	t.Run("crlf removed", func(t *testing.T) {
		cfg := api(saslSSL, "", map[string]string{"/run/kafka/password": "pw-crlf\r\n"}).mustLoad(t)
		if v := cfg.Secrets.Kafka.Global["sasl.password"].Value(); v != "pw-crlf" {
			t.Errorf("value %q, want one final line break removed", v)
		}
	})
	t.Run("empty file", func(t *testing.T) {
		f := api(saslSSL, "", map[string]string{"/run/kafka/password": "\n"})
		f.wantOneProblem(t, kafkaGlobalPath+".sasl.password", "CHK-03: ", "empty")
	})
	t.Run("missing file", func(t *testing.T) {
		f := api(saslSSL, "", nil)
		f.wantOneProblem(t, kafkaGlobalPath+".sasl.password", "CHK-03: ", "cannot read")
	})
	t.Run("relative file", func(t *testing.T) {
		f := api(strings.Replace(saslSSL, "file:///run/kafka/password", "file://run/kafka/password", 1), "", map[string]string{"run/kafka/password": "secret-relative"})
		f.wantOneProblem(t, kafkaGlobalPath+".sasl.password", "CHK-15: ", "absolute path")
		wantNoValue(t, f, "secret-relative")
	})
	t.Run("invalid base64", func(t *testing.T) {
		f := api(saslSSL+"      client.id: base64://@@secret@@\n", "", map[string]string{"/run/kafka/password": "pw"})
		f.wantOneProblem(t, kafkaGlobalPath+".client.id", "CHK-15: ", "does not decode")
		wantNoValue(t, f, "@@secret@@")
	})
	t.Run("file value checked", func(t *testing.T) {
		// In the api role the file content is known, so its value is
		// checked; the check mode sees only the form.
		y := "      security.protocol: file:///run/kafka/protocol\n"
		f := api(y, "", map[string]string{"/run/kafka/protocol": "tls-maybe-secret"})
		f.wantOneProblem(t, kafkaGlobalPath+".security.protocol", "CHK-15: ", "must be one of")
		wantNoValue(t, f, "tls-maybe-secret")
		kafkaFixture(RoleCheck, y, "").mustLoad(t)
	})
	t.Run("sasl_plaintext with ssl.ca.location", func(t *testing.T) {
		// Spec 9.8 CHK-15 (ssl.* refused with plaintext only) and Spec 7.9:
		// with sasl_plaintext the ssl.* keys load and the sink ignores them
		// (M5 review chk15-sasl-plaintext-ssl); CHK-03 still reads the path.
		f := api(strings.Replace(saslSSL, "sasl_ssl", "sasl_plaintext", 1)+"      ssl.ca.location: /etc/kafka/ca.pem\n", "",
			map[string]string{"/run/kafka/password": "pw-plain\n", "/etc/kafka/ca.pem": "CA PEM\n"})
		cfg := f.mustLoad(t)
		if g := cfg.Secrets.Kafka.Global; g["security.protocol"].Value() != "sasl_plaintext" || g["ssl.ca.location"].Value() != "/etc/kafka/ca.pem" {
			t.Errorf("resolved %v", g)
		}
	})
	t.Run("location unreadable", func(t *testing.T) {
		f := api("      security.protocol: ssl\n      ssl.ca.location: /etc/kafka/ca.pem\n", "", nil)
		f.wantOneProblem(t, kafkaGlobalPath+".ssl.ca.location", "CHK-03: ", "cannot read")
	})
	t.Run("no sink no read", func(t *testing.T) {
		// Without the sink kafka the role reads no Kafka file.
		f := newFixture(RoleAPI, minimalYAML+"events:\n  kafka:\n    producerGlobalConfig: {metadata.broker.list: \"k.events.svc:9092\", security.protocol: sasl_ssl, sasl.mechanisms: PLAIN, sasl.username: u, sasl.password: \"file:///run/kafka/password\"}\n")
		if cfg := f.mustLoad(t); cfg.Secrets.Kafka.Global != nil {
			t.Errorf("Kafka secrets resolved without the sink: %v", cfg.Secrets.Kafka.Global)
		}
	})
}

// TestPartitionKeyCandidatesTrimmed is Spec 7.9: the spaces around a key of
// events.kafka.partitionKeyCandidates are removed, in the YAML form and in
// the environment form.
func TestPartitionKeyCandidatesTrimmed(t *testing.T) {
	cfg := newFixture(RoleCheck, minimalYAML+"events: {kafka: {partitionKeyCandidates: [\" org \", \"repository\", \"  \"]}}\n").mustLoad(t)
	if got := cfg.Events.Kafka.PartitionKeyCandidates; !reflect.DeepEqual(got, []string{"org", "repository"}) {
		t.Errorf("YAML form = %q", got)
	}
	f := newFixture(RoleCheck, minimalYAML)
	f.env["PLUMBLINE_EVENTS_KAFKA_PARTITION_KEY_CANDIDATES"] = " org , repository ,"
	if got := f.mustLoad(t).Events.Kafka.PartitionKeyCandidates; !reflect.DeepEqual(got, []string{"org", "repository"}) {
		t.Errorf("environment form = %q", got)
	}
}

// TestEventStreamWarning is Spec 9.8 and Spec 7.9 (M5 Q-62): a configuration
// in which no stream reaches a configured sink gets a load warning.
func TestEventStreamWarning(t *testing.T) {
	for _, tc := range []struct {
		name, yaml string
		warn       bool
	}{
		{"typed off, log only", "events: {sinks: [log], typed: false}\n", true},
		{"typed off, raw off, kafka", "events: {sinks: [kafka], typed: false, rawStream: false, kafka: {producerGlobalConfig: {metadata.broker.list: \"k.events.svc:9092\"}}}\n", true},
		{"typed off, raw to kafka", "events: {sinks: [kafka], typed: false, kafka: {producerGlobalConfig: {metadata.broker.list: \"k.events.svc:9092\"}}}\n", false},
		{"typed on", "events: {sinks: [log]}\n", false},
		{"no sink", "events: {typed: false}\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, problems := newFixture(RoleCheck, minimalYAML+tc.yaml).load()
			if cfg == nil {
				t.Fatalf("problems: %v", problems)
			}
			w := Warnings(problems)
			got := len(w) == 1 && w[0].Path == "events.sinks" && strings.Contains(w[0].Message, "no stream reaches")
			if got != tc.warn || (!tc.warn && len(w) != 0) {
				t.Errorf("warnings = %v, want warning %v", w, tc.warn)
			}
		})
	}
}

// TestCHK16Values is UT-01 for Spec 9.8 CHK-16 (M5 Q-94, Q-96): one problem
// line for each bad value of depot.mergeConfidence; the key file follows
// Spec 9.3 and is a valid HTTP header value; the line never shows the key.
func TestCHK16Values(t *testing.T) {
	mc := func(extra string) string { return minimalYAML + "depot: {mergeConfidence: {" + extra + "}}\n" }
	for _, tc := range []struct{ name, yaml, path, text string }{
		{"datasources empty", mc("datasources: []"), "depot.mergeConfidence.datasources", "not be empty"},
		{"datasource unknown", mc("datasources: [npm, cargo]"), "depot.mergeConfidence.datasources[1]", "allowed value"},
		{"datasource twice", mc("datasources: [npm, npm]"), "depot.mergeConfidence.datasources[1]", "duplicate"},
		{"upstream query", mc("upstream: \"https://mend.example.com/?a=b\""), "depot.mergeConfidence.upstream", "no query"},
		{"upstream fragment", mc("upstream: \"https://mend.example.com/#x\""), "depot.mergeConfidence.upstream", "no fragment"},
		{"upstream user", mc("upstream: \"https://u:p@mend.example.com/\""), "depot.mergeConfidence.upstream", "credentials"},
		{"timeout 60s", mc("upstreamTimeout: 60s"), "depot.mergeConfidence.upstreamTimeout", "below 1m0s"},
		{"timeout 0", mc("upstreamTimeout: 0s"), "depot.mergeConfidence.upstreamTimeout", "or more"},
		{"queue wait negative", mc("maxQueueWait: -1s"), "depot.mergeConfidence.maxQueueWait", "negative"},
		{"ttl above 60m", mc("responseCacheTTL: 61m"), "depot.mergeConfidence.responseCacheTTL", "1h0m0s or less"},
		{"concurrency 0", mc("budget: {concurrency: 0}"), "depot.mergeConfidence.budget.concurrency", "or more"},
		{"placeholder empty", mc("placeholderToken: \"\""), "depot.mergeConfidence.placeholderToken", "not be empty"},
		{"placeholder not ascii", mc("placeholderToken: \"plümbline\""), "depot.mergeConfidence.placeholderToken", "printable ASCII"},
		{"needs depot.http", mc("enabled: true") + "  http: {enabled: false}\n", "depot.mergeConfidence.enabled", "depot.http.enabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			y := tc.yaml
			if tc.name == "needs depot.http" {
				y = minimalYAML + "depot:\n  mergeConfidence: {enabled: true}\n  http: {enabled: false}\n"
			}
			newFixture(RoleCheck, y).wantOneProblem(t, tc.path, tc.text)
		})
	}
	// The loader adds a final / to the upstream, as the CLI does.
	cfg := newFixture(RoleCheck, mc("upstream: \"https://mend.example.com/api\"")).mustLoad(t)
	if cfg.Depot.MergeConfidence.Upstream != "https://mend.example.com/api/" {
		t.Errorf("upstream = %q, want a final /", cfg.Depot.MergeConfidence.Upstream)
	}
	// The key file in the depot-http role.
	on := mc("enabled: true")
	for _, tc := range []struct{ name, key, text string }{
		{"inner line break", "mend-key-line1\nline2\n", "control character"},
		{"tab", "mend\tkey", "control character"},
		{"not ascii", "mend-kéy", "not visible ASCII"},
		{"equals placeholder", "plumbline-mc-placeholder\n", "differ from depot.mergeConfidence.placeholderToken"},
		{"empty", "\n", "empty"},
	} {
		t.Run("key "+tc.name, func(t *testing.T) {
			f := with(newFixture(RoleDepotHTTP, on), func(f *fixture) { f.files["/etc/plumbline/mc/key"] = tc.key })
			f.wantOneProblem(t, "depot.mergeConfidence.keyFile", "CHK-16: ", tc.text)
			for _, part := range strings.Split(strings.TrimSpace(tc.key), "\n") {
				if part != "" && part != "plumbline-mc-placeholder" {
					wantNoValue(t, f, part)
				}
			}
		})
	}
	// Spec 9.8 CHK-16: "upstream is an https:// URL", with no dev-mode
	// exception (unlike CHK-15 and CHK-26): an empty upstream and an
	// http:// upstream give one CHK-16 line, also with PLUMBLINE_DEV_MODE
	// and whatever the switch says (UT-01).
	key := func(f *fixture) { f.files["/etc/plumbline/mc/key"] = "mend-key\n" }
	for _, tc := range []struct {
		name string
		f    *fixture
	}{
		{"upstream empty", newFixture(RoleCheck, mc("upstream: \"\""))},
		{"upstream empty, switch on", with(newFixture(RoleDepotHTTP, mc("enabled: true, upstream: \"\"")), key)},
		{"upstream empty environment", with(newFixture(RoleDepotHTTP, on), func(f *fixture) {
			key(f)
			f.env["PLUMBLINE_MERGE_CONFIDENCE_ENDPOINT"] = ""
		})},
		{"upstream http in dev mode", with(newFixture(RoleDepotHTTP, mc("enabled: true, upstream: \"http://mend.example/\"")), func(f *fixture) {
			key(f)
			f.env["PLUMBLINE_DEV_MODE"] = "true"
		})},
		{"upstream http in dev mode, switch off", with(newFixture(RoleCheck, mc("upstream: \"http://mend.example/\"")), func(f *fixture) {
			f.env["PLUMBLINE_DEV_MODE"] = "true"
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.f.wantOneProblem(t, "depot.mergeConfidence.upstream", "CHK-16: ", "https://")
		})
	}
	// Outside dev mode the url type check already refuses http://; CHK-16
	// adds no second line.
	newFixture(RoleCheck, mc("upstream: \"http://mend.example/\"")).wantOneProblem(t, "depot.mergeConfidence.upstream", "https://")
	good := with(newFixture(RoleDepotHTTP, on), func(f *fixture) { f.files["/etc/plumbline/mc/key"] = "mend key with space\r\n" })
	if got := good.mustLoad(t).Secrets.MergeConfidenceKey.Value(); got != "mend key with space" {
		t.Errorf("key = %q, want one final line break removed", got)
	}
}

// TestMergeConfidenceDatasourcesMatchPin is Spec 9.8 CHK-16: the accepted
// datasources are the allowedValues of mergeConfidenceDatasources in
// options.json of each CLI pin.
func TestMergeConfidenceDatasourcesMatchPin(t *testing.T) {
	dirs, err := os.ReadDir("../conformance/cli/testdata")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, d := range dirs {
		b, err := os.ReadFile("../conformance/cli/testdata/" + d.Name() + "/options.json")
		if !d.IsDir() || err != nil {
			continue
		}
		var opts []struct {
			Name          string   `json:"name"`
			AllowedValues []string `json:"allowedValues"`
		}
		if err := json.Unmarshal(b, &opts); err != nil {
			t.Fatal(err)
		}
		for _, o := range opts {
			if o.Name == "mergeConfidenceDatasources" {
				n++
				if !reflect.DeepEqual(o.AllowedValues, MergeConfidenceDatasources) {
					t.Errorf("pin %s: allowedValues %v, CHK-16 %v", d.Name(), o.AllowedValues, MergeConfidenceDatasources)
				}
			}
		}
	}
	if n == 0 {
		t.Fatal("no options.json of a pin has mergeConfidenceDatasources")
	}
	if !reflect.DeepEqual(Defaults().Depot.MergeConfidence.Datasources, MergeConfidenceDatasources) {
		t.Error("the default datasources differ from the allowed values")
	}
}

// TestMergeConfidenceWarnings is Spec 9.8 (M5 Q-96): the global switch on
// without a tenant and pool pair with both switches on; a tenant or pool
// switch on while the global switch is off.
func TestMergeConfidenceWarnings(t *testing.T) {
	tenantOn := "tenants: [{id: t, orgs: [o], mergeConfidence: true}]\n"
	poolOn := poolYAML("    depot: {mergeConfidence: true}\n")
	for _, tc := range []struct {
		name, yaml string
		paths      []string
	}{
		{"global only", "depot: {mergeConfidence: {enabled: true}}\n", []string{"depot.mergeConfidence.enabled"}},
		{"global and tenant", "depot: {mergeConfidence: {enabled: true}}\n" + tenantOn, []string{"depot.mergeConfidence.enabled"}},
		{"all three", "depot: {mergeConfidence: {enabled: true}}\n" + tenantOn + poolOn, nil},
		{"tenant and pool without global", tenantOn + poolOn, []string{"tenants[0].mergeConfidence", "pools[0].depot.mergeConfidence"}},
		{"none", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, problems := newFixture(RoleCheck, minimalYAML+tc.yaml).load()
			if cfg == nil {
				t.Fatalf("problems: %v", problems)
			}
			var got []string
			for _, w := range Warnings(problems) {
				got = append(got, w.Path)
			}
			if !reflect.DeepEqual(got, tc.paths) {
				t.Errorf("warnings at %v, want %v: %v", got, tc.paths, problems)
			}
		})
	}
}

// TestRemediateChecks is UT-01 for the remediate parts of Spec 9.8 CHK-07,
// CHK-09 and CHK-23 (Spec 4.11.2, 4.11.3, 4.11.4; M5 Q-67, Q-68, Q-77,
// Q-78): one problem line for each bad case.
func TestRemediateChecks(t *testing.T) {
	on := minimalYAML + remediateReady + "tenants: [{id: t, orgs: [Acme]}]\n"
	runChk(t, "CHK-07", []chkCase{
		{"orgs key in no tenant", newFixture(RoleCheck, on+"schedulers: {remediate: {orgs: {acme: {minSeverity: LOW}}}}\n"),
			newFixture(RoleCheck, on+"schedulers: {remediate: {orgs: {acne: {minSeverity: LOW}}}}\n"), "schedulers.remediate.orgs.acne", "in no tenants[].orgs"},
		{"orgs keys equal without case", nil,
			newFixture(RoleCheck, on+"schedulers: {remediate: {orgs: {acme: {minSeverity: LOW}, ACME: {minSeverity: HIGH}}}}\n"), "schedulers.remediate.orgs.acme", "without case"},
	})
	runChk(t, "CHK-09", []chkCase{
		{"global preset", newFixture(RoleCheck, on+"schedulers: {remediate: {preset: {force: {osvVulnerabilityAlerts: true}}}}\n"),
			newFixture(RoleCheck, on+"schedulers: {remediate: {preset: {force: {osvVulnerabilityAlerts: false}}}}\n"), "schedulers.remediate.preset.force.osvVulnerabilityAlerts", "refused in a remediate preset"},
		{"tenant preset", nil, newFixture(RoleCheck, minimalYAML+"tenants: [{id: t, orgs: [o], remediate: {preset: {force: {osvVulnerabilityAlerts: false}}}}]\n"), "tenants[0].remediate.preset.force.osvVulnerabilityAlerts", "refused"},
		{"org preset", nil, newFixture(RoleCheck, on+"schedulers: {remediate: {orgs: {acme: {preset: {force: {osvVulnerabilityAlerts: false}}}}}}\n"), "schedulers.remediate.orgs.acme.preset.force.osvVulnerabilityAlerts", "refused"},
	})
	g := "schedulers: {remediate: {enabled: true}}\n"
	noAPI := minimalYAML + poolYAML("") + "tenants: [{id: t, orgs: [Acme]}]\n"
	runChk(t, "CHK-23", []chkCase{
		{"depot.http off", newFixture(RoleCheck, on+g), newFixture(RoleCheck, on+g+"depot: {http: {enabled: false}}\n"), "depot.http.enabled", "must be true"},
		{"osv rule", nil, newFixture(RoleCheck, on+g+"depot: {http: {hosts: [{host: osv-vulnerabilities.storage.googleapis.com, rules: [{path: /npm/all.zip, class: osv}]}, {host: github.com, otherPaths: pass}]}}\n"),
			"depot.http.hosts", "/Maven/all.zip, /crates.io/all.zip, /Go/all.zip"},
		{"reporting off", nil, newFixture(RoleCheck, noAPI+g+"api: {enableReporting: false, betaPackagesEnabled: true}\n"), "api.enableReporting", "must be true"},
		{"packages off", nil, newFixture(RoleCheck, noAPI+g+"api: {enableReporting: true, betaPackagesEnabled: false}\n"), "api.betaPackagesEnabled", "must be true"},
		{"no index pool", nil, newFixture(RoleCheck, minimalYAML+"api: {enableReporting: true, betaPackagesEnabled: true}\n"+poolYAML("    packageIndex: false\n")+"tenants: [{id: t, orgs: [o]}]\n"+g), "pools", "packageIndex: true"},
		{"tenant-only switch", nil, newFixture(RoleCheck, minimalYAML+"tenants: [{id: t, orgs: [o], remediate: {enabled: true}}]\n"+poolYAML("")+"api: {enableReporting: true}\n"), "api.betaPackagesEnabled", "must be true"},
	})
	// Off for every tenant: no remediate rule applies (the product defaults).
	newFixture(RoleCheck, minimalYAML+g+"depot: {http: {enabled: false}}\n").mustLoad(t)
	newFixture(RoleCheck, minimalYAML+g+"tenants: [{id: t, orgs: [o], remediate: {enabled: false}}]\ndepot: {http: {enabled: false}}\n").mustLoad(t)
}

// TestRemediatePackageIndexWarning is Spec 9.8 (M5 Q-68): a pool with
// packageIndex: false while another pool has it on and the remediate
// scheduler is on for a tenant.
func TestRemediatePackageIndexWarning(t *testing.T) {
	two := poolYAML("  - name: q\n    image: ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:" + digest + "\n    packageIndex: false\n")
	base := minimalYAML + "api: {enableReporting: true, betaPackagesEnabled: true}\ntenants: [{id: t, orgs: [o]}]\n" + two
	cfg, problems := newFixture(RoleCheck, base+"schedulers: {remediate: {enabled: true}}\n").load()
	w := Warnings(problems)
	if cfg == nil || len(w) != 1 || w[0].Path != "pools[1].packageIndex" || !strings.Contains(w[0].Message, "does not see") {
		t.Errorf("warnings = %v (problems %v)", w, problems)
	}
	if _, problems := newFixture(RoleCheck, base).load(); len(Warnings(problems)) != 0 {
		t.Errorf("remediate off: warnings %v", problems)
	}
}

// TestOSVEcosystemsMatchSpec: the ecosystems of the CHK-23 allowlist rule
// are the right column of the table of Spec 4.11.6, and the default
// allowlist passes the rule.
func TestOSVEcosystemsMatchSpec(t *testing.T) {
	b, err := os.ReadFile("../../docs/specification/04-discovery-scheduling.md")
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(string(b), "| Datasource | OSV ecosystem |")
	if i < 0 {
		t.Fatal("Spec 4.11.6 table not found")
	}
	cell := regexp.MustCompile("`([^`]+)`")
	var want []string
	for _, l := range strings.Split(string(b[i:]), "\n")[2:] {
		if !strings.HasPrefix(l, "|") {
			break
		}
		cols := strings.Split(l, "|")
		if m := cell.FindStringSubmatch(cols[2]); m != nil {
			want = append(want, m[1])
		}
	}
	if !reflect.DeepEqual(want, OSVEcosystems) {
		t.Errorf("OSVEcosystems = %v, Spec 4.11.6 %v", OSVEcosystems, want)
	}
	for _, eco := range OSVEcosystems {
		if !hostAllows(DefaultDepotHosts(), OSVExportHost, "/"+eco+"/all.zip") {
			t.Errorf("the default allowlist refuses /%s/all.zip", eco)
		}
	}
}

// TestCoderpunchValuesNoWarning is UT-01 (M5T-16): the coderpunch values of
// Spec 12.10 load with no warning and with Merge Confidence off, also with
// the remediate scheduler on.
func TestCoderpunchValuesNoWarning(t *testing.T) {
	data, err := os.ReadFile("testdata/coderpunch-12.10.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(RoleController, string(data))
	f.files["/etc/plumbline/secrets/tenants/coderpunch/host-rules.json"] = `[{"matchHost": "ghcr.io", "username": "owner", "password": "ghp_readonly_token"}]`
	cfg, problems := f.load()
	if cfg == nil || len(problems) != 0 {
		t.Fatalf("problems or warnings: %v", problems)
	}
	if cfg.Depot.MergeConfidence.Enabled || !cfg.RemediateOn() {
		t.Errorf("mergeConfidence %v, remediate on %v", cfg.Depot.MergeConfidence.Enabled, cfg.RemediateOn())
	}
}
