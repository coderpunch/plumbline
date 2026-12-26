package kafkacfg

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl"
	"github.com/youmark/pkcs8"

	"github.com/coderpunch/plumbline/internal/config"
)

func newClient(t *testing.T, opts []kgo.Opt) *kgo.Client {
	t.Helper()
	cl, err := kgo.NewClient(opts...)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(cl.Close)
	return cl
}

func kafkaCfg(global, topic map[string]string) config.EventsKafka {
	return config.EventsKafka{ProducerGlobalConfig: global, TopicConfig: topic, Topic: "plumbline-events"}
}

// UT-15 (Spec 7.9 "Kafka option rules"): an absent key takes the
// librdkafka default, set explicitly; client.id defaults to plumbline; the
// client never creates a topic.
func TestDefaults(t *testing.T) {
	opts, err := Build(kafkaCfg(map[string]string{"metadata.broker.list": "kafka-0:9092, kafka-1:9093"}, nil), config.KafkaSecrets{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	cl := newClient(t, opts)
	checks := []struct {
		opt  any
		want any
	}{
		{kgo.ClientID, "plumbline"}, // Spec 7.9: the literal default, not the constant
		{kgo.DefaultProduceTopic, "plumbline-events"},
		{kgo.ProducerLinger, 5 * time.Millisecond},
		{kgo.RecordDeliveryTimeout, 300 * time.Second},
		{kgo.RequiredAcks, kgo.AllISRAcks()},
		{kgo.DisableIdempotentWrite, true},
		{kgo.AllowAutoTopicCreation, false},
	}
	for _, c := range checks {
		if got := cl.OptValue(c.opt); got != c.want {
			t.Errorf("%T: got %v, want %v", c.opt, got, c.want)
		}
	}
	if got := cl.OptValue(kgo.SeedBrokers).([]string); strings.Join(got, ",") != "kafka-0:9092,kafka-1:9093" {
		t.Errorf("seed brokers %v", got)
	}
	// Spec 7.9: a broker without a port has the port 9092 (librdkafka).
	opts, err = Build(kafkaCfg(map[string]string{"bootstrap.servers": "kafka-0, [fd00::7], 10.0.0.7:9093"}, nil), config.KafkaSecrets{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := newClient(t, opts).OptValue(kgo.SeedBrokers).([]string); strings.Join(got, ",") != "kafka-0:9092,[fd00::7]:9092,10.0.0.7:9093" {
		t.Errorf("seed brokers without a port %v", got)
	}
	if got := cl.OptValue(kgo.ProducerBatchCompression).([]kgo.CompressionCodec); len(got) != 1 || got[0] != kgo.NoCompression() {
		t.Errorf("compression %v, want none", got)
	}
	// Spec 7.9: plaintext dials without TLS.
	b := newBroker(t, &tls.Config{Certificates: []tls.Certificate{newPKI(t).serverCert(t)}})
	if isTLS, err := connect(t, cl, b.addr); err != nil || isTLS {
		t.Errorf("plaintext: TLS %v (error %v), want a connection without TLS", isTLS, err)
	}
	if got := cl.OptValue(kgo.SASL).([]sasl.Mechanism); len(got) != 0 {
		t.Errorf("sasl %v", got)
	}
}

// UT-15 (Spec 7.9 "Global key" and "Topic key" tables): each key and each
// alias maps to its franz-go option.
func TestKeyMap(t *testing.T) {
	broker := map[string]string{"bootstrap.servers": "b:9092"}
	with := func(m map[string]string) map[string]string {
		out := map[string]string{"bootstrap.servers": "b:9092"}
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	cases := []struct {
		name          string
		global, topic map[string]string
		opt           any
		want          any
	}{
		{"metadata.broker.list", map[string]string{"metadata.broker.list": "x:1"}, nil, kgo.SeedBrokers, "x:1"},
		{"bootstrap.servers", broker, nil, kgo.SeedBrokers, "b:9092"},
		{"client.id", with(map[string]string{"client.id": "pl-1"}), nil, kgo.ClientID, "pl-1"},
		{"compression.codec gzip", with(map[string]string{"compression.codec": "gzip"}), nil, kgo.ProducerBatchCompression, kgo.GzipCompression()},
		{"compression.type snappy", with(map[string]string{"compression.type": "snappy"}), nil, kgo.ProducerBatchCompression, kgo.SnappyCompression()},
		{"compression lz4", with(map[string]string{"compression.codec": "lz4"}), nil, kgo.ProducerBatchCompression, kgo.Lz4Compression()},
		{"compression zstd", with(map[string]string{"compression.codec": "zstd"}), nil, kgo.ProducerBatchCompression, kgo.ZstdCompression()},
		{"topic compression overrides", with(map[string]string{"compression.codec": "gzip"}), map[string]string{"compression.codec": "zstd"}, kgo.ProducerBatchCompression, kgo.ZstdCompression()},
		{"topic compression.type alias", broker, map[string]string{"compression.type": "lz4"}, kgo.ProducerBatchCompression, kgo.Lz4Compression()},
		{"topic compression inherit", with(map[string]string{"compression.codec": "gzip"}), map[string]string{"compression.codec": "inherit"}, kgo.ProducerBatchCompression, kgo.GzipCompression()},
		{"enable.idempotence true", with(map[string]string{"enable.idempotence": "true"}), nil, kgo.DisableIdempotentWrite, false},
		{"enable.idempotence false", with(map[string]string{"enable.idempotence": "false"}), nil, kgo.DisableIdempotentWrite, true},
		// Spec 7.9 "Kafka option rules", Defaults (M5 review m5s4
		// raw-batch-oom): with idempotent writes, the records of a call end
		// with the deadline of the call too.
		{"enable.idempotence true ends the records with the call", with(map[string]string{"enable.idempotence": "true"}), nil, kgo.AllowIdempotentProduceCancellation, true},
		{"queue.buffering.max.ms", with(map[string]string{"queue.buffering.max.ms": "250"}), nil, kgo.ProducerLinger, 250 * time.Millisecond},
		{"linger.ms float", with(map[string]string{"linger.ms": "0.5"}), nil, kgo.ProducerLinger, 500 * time.Microsecond},
		{"linger.ms 0", with(map[string]string{"linger.ms": "0"}), nil, kgo.ProducerLinger, time.Duration(0)},
		{"request.required.acks 1", broker, map[string]string{"request.required.acks": "1"}, kgo.RequiredAcks, kgo.LeaderAck()},
		{"acks 0", broker, map[string]string{"acks": "0"}, kgo.RequiredAcks, kgo.NoAck()},
		{"acks -1", broker, map[string]string{"acks": "-1"}, kgo.RequiredAcks, kgo.AllISRAcks()},
		{"message.timeout.ms", broker, map[string]string{"message.timeout.ms": "1500"}, kgo.RecordDeliveryTimeout, 1500 * time.Millisecond},
		{"delivery.timeout.ms 0 means no timeout", broker, map[string]string{"delivery.timeout.ms": "0"}, kgo.RecordDeliveryTimeout, time.Duration(0)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			opts, err := Build(kafkaCfg(c.global, c.topic), config.KafkaSecrets{}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			got := newClient(t, opts).OptValue(c.opt)
			switch v := got.(type) {
			case []string:
				got = strings.Join(v, ",")
			case []kgo.CompressionCodec:
				if len(v) != 1 {
					t.Fatalf("codecs %v", v)
				}
				got = v[0]
			}
			if got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// UT-15: the values that config.Secrets.Kafka holds after the resolution
// of file:// and base64:// replace the reference of the map (Spec 7.9,
// EE-197); a reference without a resolved value is an error.
func TestResolvedValues(t *testing.T) {
	global := map[string]string{
		"metadata.broker.list": "base64://YjoxMjM0",
		"security.protocol":    "sasl_plaintext",
		"sasl.mechanism":       "SCRAM-SHA-512",
		"sasl.username":        "file:///etc/plumbline/secrets/kafka/user",
		"sasl.password":        "file:///etc/plumbline/secrets/kafka/password",
	}
	s := config.KafkaSecrets{Global: map[string]config.Secret{
		"metadata.broker.list": config.NewSecret("b:1234"),
		"sasl.username":        config.NewSecret("svc"),
		"sasl.password":        config.NewSecret("s3cret-password"),
	}}
	st, err := Parse(kafkaCfg(global, nil), s)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(st.Brokers, ",") != "b:1234" || st.Username != "svc" || st.Password.Value() != "s3cret-password" || st.Mechanism != "SCRAM-SHA-512" {
		t.Fatalf("settings %+v", st)
	}
	opts, err := st.Opts(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if m := newClient(t, opts).OptValue(kgo.SASL).([]sasl.Mechanism); len(m) != 1 || m[0].Name() != "SCRAM-SHA-512" {
		t.Errorf("SASL mechanisms %v", m)
	}
	_, err = Parse(kafkaCfg(global, nil), config.KafkaSecrets{})
	if err == nil || !strings.Contains(err.Error(), "metadata.broker.list: the file:// or base64:// value is not resolved") {
		t.Errorf("unresolved: %v", err)
	}
}

// Spec 7.9 "Kafka option rules" (file:// and base64:// values; M5 review
// m5s4 kafkacfg-resolved-reference): a resolved value is the value as it
// is, also when its text starts with file:// or base64://, for example a
// password file whose content starts with base64://, or a client.id that a
// base64:// value decodes to file://x. Only a value without its resolved
// form is "not resolved".
func TestResolvedValueLikeReference(t *testing.T) {
	const password = "base64://c2VjcmV0LXBhc3N3b3Jk" // the content of the file
	global := map[string]string{
		"bootstrap.servers": "b:1234",
		"client.id":         "base64://ZmlsZTovL3g=",
		"security.protocol": "sasl_plaintext",
		"sasl.mechanism":    "PLAIN",
		"sasl.username":     "svc",
		"sasl.password":     "file:///etc/plumbline/secrets/kafka/password",
	}
	s := config.KafkaSecrets{Global: map[string]config.Secret{
		"client.id":     config.NewSecret("file://x"),
		"sasl.password": config.NewSecret(password),
	}}
	st, err := Parse(kafkaCfg(global, nil), s)
	if err != nil {
		t.Fatal(err)
	}
	if st.ClientID != "file://x" || st.Password.Value() != password {
		t.Fatalf("client.id %q, the password is the content of the file: %v", st.ClientID, st.Password.Value() == password)
	}
	opts, err := st.Opts(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if id := newClient(t, opts).OptValue(kgo.ClientID); id != "file://x" {
		t.Errorf("client id %v, want file://x", id)
	}
}

// UT-15 (Spec 7.9 key tables, option rules; M5 Q-48, Q-51): each refused
// value gives an error that names the key, and never shows the value.
func TestRefused(t *testing.T) {
	const secretValue = "do-not-print-me"
	cases := []struct {
		name          string
		global, topic map[string]string
		secrets       config.KafkaSecrets
		want          string
	}{
		{"unknown key", map[string]string{"bootstrap.servers": "b:1", "socket.timeout.ms": "1"}, nil, config.KafkaSecrets{}, "producerGlobalConfig.socket.timeout.ms: the key is not a mapped librdkafka key"},
		{"unknown topic key", map[string]string{"bootstrap.servers": "b:1"}, map[string]string{"linger.ms": "1"}, config.KafkaSecrets{}, "topicConfig.linger.ms: the key is not a mapped librdkafka key"},
		{"key and alias", map[string]string{"bootstrap.servers": "b:1", "metadata.broker.list": "c:1"}, nil, config.KafkaSecrets{}, "bootstrap.servers and metadata.broker.list are the same key"},
		{"topic key and alias", map[string]string{"bootstrap.servers": "b:1"}, map[string]string{"acks": "1", "request.required.acks": "1"}, config.KafkaSecrets{}, "acks and request.required.acks are the same key"},
		{"no broker", map[string]string{"client.id": "x"}, nil, config.KafkaSecrets{}, "needs metadata.broker.list or bootstrap.servers"},
		{"bad broker", map[string]string{"bootstrap.servers": "b:0"}, nil, config.KafkaSecrets{}, "bootstrap.servers: must be a comma-separated list of host or host:port"},
		{"bad broker host", map[string]string{"bootstrap.servers": "a/b:9092"}, nil, config.KafkaSecrets{}, "bootstrap.servers: must be a comma-separated list of host or host:port"},
		{"bad port", map[string]string{"bootstrap.servers": "b:99999"}, nil, config.KafkaSecrets{}, "bootstrap.servers: must be a comma-separated list"},
		{"protocol", map[string]string{"bootstrap.servers": "b:1", "security.protocol": "SSL"}, nil, config.KafkaSecrets{}, "security.protocol: must be plaintext, ssl"},
		{"gssapi", map[string]string{"bootstrap.servers": "b:1", "security.protocol": "sasl_ssl", "sasl.mechanisms": "GSSAPI"}, nil, config.KafkaSecrets{}, "sasl.mechanisms: must be PLAIN"},
		{"compression", map[string]string{"bootstrap.servers": "b:1", "compression.codec": "brotli"}, nil, config.KafkaSecrets{}, "compression.codec: must be one of none"},
		{"global inherit", map[string]string{"bootstrap.servers": "b:1", "compression.codec": "inherit"}, nil, config.KafkaSecrets{}, "producerGlobalConfig.compression.codec: must be one of"},
		{"idempotence", map[string]string{"bootstrap.servers": "b:1", "enable.idempotence": "yes"}, nil, config.KafkaSecrets{}, "enable.idempotence: must be true or false"},
		{"linger range", map[string]string{"bootstrap.servers": "b:1", "linger.ms": "900001"}, nil, config.KafkaSecrets{}, "linger.ms: must be a number from 0 to 900000"},
		{"linger negative", map[string]string{"bootstrap.servers": "b:1", "queue.buffering.max.ms": "-1"}, nil, config.KafkaSecrets{}, "queue.buffering.max.ms: must be a number"},
		// Spec 7.9: the parser of CHK-15 (config.KafkaLingerMs, M5 review chk15-linger-float).
		{"linger fraction range", map[string]string{"bootstrap.servers": "b:1", "linger.ms": "900000.5"}, nil, config.KafkaSecrets{}, "linger.ms: must be a number from 0 to 900000"},
		{"linger exponent", map[string]string{"bootstrap.servers": "b:1", "linger.ms": "1e3"}, nil, config.KafkaSecrets{}, "linger.ms: must be a number from 0 to 900000"},
		{"linger plus", map[string]string{"bootstrap.servers": "b:1", "linger.ms": "+5"}, nil, config.KafkaSecrets{}, "linger.ms: must be a number from 0 to 900000"},
		{"linger Inf", map[string]string{"bootstrap.servers": "b:1", "linger.ms": "Inf"}, nil, config.KafkaSecrets{}, "linger.ms: must be a number from 0 to 900000"},
		{"acks range", map[string]string{"bootstrap.servers": "b:1"}, map[string]string{"acks": "2"}, config.KafkaSecrets{}, "topicConfig.acks: must be -1, 0 or 1"},
		{"acks all text", map[string]string{"bootstrap.servers": "b:1"}, map[string]string{"acks": "all"}, config.KafkaSecrets{}, "topicConfig.acks: must be -1, 0 or 1"},
		{"message timeout", map[string]string{"bootstrap.servers": "b:1"}, map[string]string{"message.timeout.ms": "2147483648"}, config.KafkaSecrets{}, "message.timeout.ms: must be an integer from 0 to 2147483647"},
		{"idempotence with acks 1", map[string]string{"bootstrap.servers": "b:1", "enable.idempotence": "true"}, map[string]string{"acks": "1"}, config.KafkaSecrets{}, "producerGlobalConfig.enable.idempotence: true needs events.kafka.topicConfig.acks -1"},
		{"sasl key with plaintext", map[string]string{"bootstrap.servers": "b:1", "sasl.username": "u"}, nil, config.KafkaSecrets{}, "sasl.username: needs security.protocol sasl_plaintext or sasl_ssl"},
		{"ssl key with plaintext", map[string]string{"bootstrap.servers": "b:1", "ssl.ca.location": "/ca.pem"}, nil, config.KafkaSecrets{}, "ssl.ca.location: needs security.protocol ssl or sasl_ssl"},
		{"sasl without password", map[string]string{"bootstrap.servers": "b:1", "security.protocol": "sasl_ssl", "sasl.mechanisms": "PLAIN", "sasl.username": "u"}, nil, config.KafkaSecrets{}, "sasl.password: security.protocol sasl_ssl needs the key"},
		{"sasl without mechanism", map[string]string{"bootstrap.servers": "b:1", "security.protocol": "sasl_plaintext", "sasl.username": "u", "sasl.password": "file:///p"}, nil, config.KafkaSecrets{Global: map[string]config.Secret{"sasl.password": config.NewSecret(secretValue)}}, "sasl.mechanisms: security.protocol sasl_plaintext needs the key"},
		{"literal password", map[string]string{"bootstrap.servers": "b:1", "security.protocol": "sasl_ssl", "sasl.mechanisms": "PLAIN", "sasl.username": "u", "sasl.password": secretValue}, nil, config.KafkaSecrets{}, "sasl.password: must be a file:// value"},
		{"location file://", map[string]string{"bootstrap.servers": "b:1", "security.protocol": "ssl", "ssl.ca.location": "file:///ca.pem"}, nil, config.KafkaSecrets{Global: map[string]config.Secret{"ssl.ca.location": config.NewSecret(secretValue)}}, "ssl.ca.location: takes a plain absolute path; file:// and base64:// are refused"},
		{"location base64://", map[string]string{"bootstrap.servers": "b:1", "security.protocol": "ssl", "ssl.key.location": "base64://eA==", "ssl.certificate.location": "/c.pem"}, nil, config.KafkaSecrets{}, "ssl.key.location: takes a plain absolute path"},
		{"relative location", map[string]string{"bootstrap.servers": "b:1", "security.protocol": "ssl", "ssl.ca.location": "ca.pem"}, nil, config.KafkaSecrets{}, "ssl.ca.location: must be a plain absolute path"},
		{"cert without key", map[string]string{"bootstrap.servers": "b:1", "security.protocol": "ssl", "ssl.certificate.location": "/c.pem"}, nil, config.KafkaSecrets{}, "ssl.certificate.location and ssl.key.location must be set together"},
		{"key password without key", map[string]string{"bootstrap.servers": "b:1", "security.protocol": "ssl", "ssl.key.password": "file:///p"}, nil, config.KafkaSecrets{Global: map[string]config.Secret{"ssl.key.password": config.NewSecret(secretValue)}}, "ssl.key.password: needs ssl.key.location"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse(kafkaCfg(c.global, c.topic), c.secrets)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %v, want %q", err, c.want)
			}
			if strings.Contains(err.Error(), secretValue) {
				t.Fatalf("the error shows a value: %v", err)
			}
		})
	}
}

// testPKI is a CA, a client certificate and its key, written to files.
type testPKI struct {
	dir                     string
	caPEM, certPEM, keyPEM  []byte
	key                     *ecdsa.PrivateKey
	caPath, certPath, keyAt string
	caCert                  *x509.Certificate
	caKey                   *ecdsa.PrivateKey
}

func newPKI(t *testing.T) *testPKI {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test ca"}, IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "plumbline"},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(key)
	p := &testPKI{dir: t.TempDir(), key: key, caCert: caCert, caKey: caKey,
		caPEM:   pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		keyPEM:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
	}
	p.caPath, p.certPath, p.keyAt = p.write(t, "ca.pem", p.caPEM), p.write(t, "cert.pem", p.certPEM), p.write(t, "key.pem", p.keyPEM)
	return p
}

func (p *testPKI) write(t *testing.T, name string, b []byte) string {
	t.Helper()
	path := p.dir + "/" + name
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// legacyKey is the key in the legacy encrypted PEM form (DEK-Info).
func (p *testPKI) legacyKey(t *testing.T, password string) []byte {
	t.Helper()
	der, _ := x509.MarshalECPrivateKey(p.key)
	//nolint:staticcheck // the test makes the legacy form that the sink must read.
	b, err := x509.EncryptPEMBlock(rand.Reader, "EC PRIVATE KEY", der, []byte(password), x509.PEMCipherAES256)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(b)
}

// pkcs8Key is the key as an encrypted PKCS#8 block (PBES2, PBKDF2 with
// HMAC-SHA256 and AES-256-CBC: the default of OpenSSL 3).
func (p *testPKI) pkcs8Key(t *testing.T, password string) []byte {
	t.Helper()
	der, err := pkcs8.MarshalPrivateKey(p.key, []byte(password), &pkcs8.Opts{
		Cipher:  pkcs8.AES256CBC,
		KDFOpts: pkcs8.PBKDF2Opts{SaltSize: 16, IterationCount: 2048, HMACHash: crypto.SHA256},
	})
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED PRIVATE KEY", Bytes: der})
}

// UT-15 (Spec 7.9 option rules: location keys, trust, key password): the
// TLS dialer offers TLS 1.2 or newer, trusts the CA of ssl.ca.location, and
// sends the client certificate with the key in each supported form. The
// broker has a certificate of the CA of ssl.ca.location and requires a
// client certificate of that CA.
func TestTLS(t *testing.T) {
	p := newPKI(t)
	b := newBroker(t, &tls.Config{Certificates: []tls.Certificate{p.serverCert(t)},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: p.caPool()})
	const pw = "key-password-1"
	legacy := p.write(t, "legacy.pem", p.legacyKey(t, pw))
	enc := p.write(t, "pkcs8.pem", p.pkcs8Key(t, pw))
	base := map[string]string{"bootstrap.servers": "b:9093", "security.protocol": "ssl",
		"ssl.ca.location": p.caPath, "ssl.certificate.location": p.certPath}
	cases := []struct {
		name     string
		key      string
		password string
		want     string // "" ok
	}{
		{"plain key", p.keyAt, "", ""},
		{"plain key with a password", p.keyAt, pw, ""},
		{"legacy encrypted", legacy, pw, ""},
		{"pkcs8 encrypted", enc, pw, ""},
		{"legacy without password", legacy, "", "ssl.key.location: the key is encrypted; set ssl.key.password"},
		{"pkcs8 without password", enc, "", "ssl.key.location: the key is encrypted; set ssl.key.password"},
		{"legacy wrong password", legacy, "wrong-password", "ssl.key.location: the key does not decrypt"},
		{"pkcs8 wrong password", enc, "wrong-password", "ssl.key.location: the key does not decrypt with ssl.key.password"},
		{"no key", p.caPath, "", "ssl.key.location: the file has no PEM private key"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := map[string]string{"ssl.key.location": c.key}
			for k, v := range base {
				g[k] = v
			}
			s := config.KafkaSecrets{}
			if c.password != "" {
				g["ssl.key.password"] = "file:///etc/plumbline/secrets/kafka/key-password"
				s.Global = map[string]config.Secret{"ssl.key.password": config.NewSecret(c.password)}
			}
			opts, err := Build(kafkaCfg(g, nil), s, Options{})
			if c.want != "" {
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("error %v, want %q", err, c.want)
				}
				if c.password != "" && strings.Contains(err.Error(), c.password) {
					t.Fatal("the error shows the password")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			isTLS, err := connectOpts(t, opts, b.addr)
			if err != nil || !isTLS {
				t.Fatalf("handshake: TLS %v, error %v; want the CA of ssl.ca.location trusted and the client certificate sent", isTLS, err)
			}
			if v := b.lowestVersion(); v != tls.VersionTLS12 {
				t.Errorf("the lowest offered TLS version is %#x, want TLS 1.2 (%#x)", v, tls.VersionTLS12)
			}
		})
	}
	// The broker refuses a client without a certificate, so a handshake
	// above shows that the client sent its certificate.
	g := map[string]string{"bootstrap.servers": "b:9093", "security.protocol": "ssl", "ssl.ca.location": p.caPath}
	opts, err := Build(kafkaCfg(g, nil), config.KafkaSecrets{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := connectOpts(t, opts, b.addr); err == nil {
		t.Error("the broker accepted a client without a certificate")
	}
}

// UT-15 (Spec 7.9 trust rule): without ssl.ca.location the dialer trusts
// the CAs of the client HTTPS options (Spec 11.8.3) and no other CA; a file
// that cannot be read names its key.
func TestTrustClientHTTPS(t *testing.T) {
	p := newPKI(t)
	g := map[string]string{"bootstrap.servers": "b:9093", "security.protocol": "ssl"}
	opts, err := Build(kafkaCfg(g, nil), config.KafkaSecrets{}, Options{ClientHTTPS: &config.ClientHTTPSConfig{CA: []string{string(p.caPEM)}}})
	if err != nil {
		t.Fatal(err)
	}
	cl := newClient(t, opts)
	b := newBroker(t, &tls.Config{Certificates: []tls.Certificate{p.serverCert(t)}})
	if _, err := connect(t, cl, b.addr); err != nil {
		t.Errorf("the client HTTPS CA is not trusted: %v", err)
	}
	other := newBroker(t, &tls.Config{Certificates: []tls.Certificate{newPKI(t).serverCert(t)}})
	if _, err := connect(t, cl, other.addr); err == nil {
		t.Error("a broker of an unknown CA passed: verification is off")
	}
	g["ssl.ca.location"] = "/nonexistent/ca.pem"
	_, err = Build(kafkaCfg(g, nil), config.KafkaSecrets{}, Options{ReadFile: func(string) ([]byte, error) { return nil, errors.New("gone") }})
	if err == nil || !strings.Contains(err.Error(), "ssl.ca.location: cannot read the file") {
		t.Errorf("error %v", err)
	}
}

// UT-15 (Spec 7.9 "Kafka sink": security.protocol gives the TLS dialer and
// SASL, sasl.mechanisms PLAIN, SCRAM-SHA-256 and SCRAM-SHA-512 map to
// pkg/sasl/plain and pkg/sasl/scram; "The map from each key to a franz-go
// option must pass a test"): sasl_ssl dials TLS 1.2 or newer, sasl_plaintext
// dials without TLS, each mechanism has its name, and the first client
// message carries the user (and for PLAIN the password) in the order of the
// mechanism.
func TestSASLAndTLS(t *testing.T) {
	const user, pass = "svc-user", "pa55-word"
	p := newPKI(t)
	b := newBroker(t, &tls.Config{Certificates: []tls.Certificate{p.serverCert(t)}})
	cases := []struct {
		protocol, mechanism string
		tls                 bool
		first               string // the first client message, or for SCRAM a part of it
	}{
		{"sasl_ssl", "PLAIN", true, "\x00" + user + "\x00" + pass},
		{"sasl_plaintext", "SCRAM-SHA-256", false, "n=" + user + ","},
		{"sasl_ssl", "SCRAM-SHA-512", true, "n=" + user + ","},
	}
	for _, c := range cases {
		t.Run(c.protocol+" "+c.mechanism, func(t *testing.T) {
			g := map[string]string{"bootstrap.servers": "b:9092", "security.protocol": c.protocol, "sasl.mechanisms": c.mechanism,
				"sasl.username": "file:///etc/plumbline/secrets/kafka/user", "sasl.password": "file:///etc/plumbline/secrets/kafka/password"}
			s := config.KafkaSecrets{Global: map[string]config.Secret{"sasl.username": config.NewSecret(user), "sasl.password": config.NewSecret(pass)}}
			opts, err := Build(kafkaCfg(g, nil), s, Options{ClientHTTPS: &config.ClientHTTPSConfig{CA: []string{string(p.caPEM)}}})
			if err != nil {
				t.Fatal(err)
			}
			cl := newClient(t, opts)
			isTLS, err := connect(t, cl, b.addr)
			if c.tls && (err != nil || !isTLS || b.lowestVersion() != tls.VersionTLS12) {
				t.Errorf("%s: TLS %v, error %v, lowest offered version %#x; want a TLS connection with TLS 1.2 or newer", c.protocol, isTLS, err, b.lowestVersion())
			}
			if !c.tls && (err != nil || isTLS) {
				t.Errorf("%s: TLS %v (error %v), want a connection without TLS", c.protocol, isTLS, err)
			}
			ms := cl.OptValue(kgo.SASL).([]sasl.Mechanism)
			if len(ms) != 1 || ms[0].Name() != c.mechanism {
				t.Fatalf("mechanisms %v, want %s", ms, c.mechanism)
			}
			_, msg, err := ms[0].Authenticate(context.Background(), "b:9092")
			if err != nil {
				t.Fatal(err)
			}
			if c.mechanism == "PLAIN" && string(msg) != c.first {
				t.Errorf("PLAIN message %q, want %q", msg, c.first)
			}
			if c.mechanism != "PLAIN" && (!strings.Contains(string(msg), c.first) || strings.Contains(string(msg), pass)) {
				t.Errorf("SCRAM first message %q, want %q and no password", msg, c.first)
			}
		})
	}
}

// UT-15 (Spec 9.8 CHK-15: ssl.* keys are refused with plaintext only; Spec
// 7.9: one table, the same cases as CHK-15; EE-197): with sasl_plaintext the
// ssl.* keys are accepted and ignored, as librdkafka does. The sink dials
// without TLS, reads no ssl.* file, and the pair rules, which hold with the
// protocol ssl or sasl_ssl, do not apply (M5 review chk15-sasl-plaintext-ssl).
func TestSSLKeysIgnoredWithSASLPlaintext(t *testing.T) {
	base := map[string]string{"bootstrap.servers": "b:9092", "security.protocol": "sasl_plaintext", "sasl.mechanisms": "PLAIN",
		"sasl.username": "u", "sasl.password": "file:///etc/plumbline/secrets/kafka/password"}
	s := config.KafkaSecrets{Global: map[string]config.Secret{"sasl.password": config.NewSecret("pw-value"), "ssl.key.password": config.NewSecret("kp-value")}}
	missing := filepath.Join(t.TempDir(), "missing.pem")
	b := newBroker(t, &tls.Config{Certificates: []tls.Certificate{newPKI(t).serverCert(t)}})
	for name, extra := range map[string]map[string]string{
		"ssl.ca.location":          {"ssl.ca.location": missing},
		"certificate without key":  {"ssl.certificate.location": missing},
		"key password without key": {"ssl.key.password": "file:///etc/plumbline/secrets/kafka/kp"},
	} {
		t.Run(name, func(t *testing.T) {
			g := maps.Clone(base)
			maps.Copy(g, extra)
			opts, err := Build(kafkaCfg(g, nil), s, Options{})
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if isTLS, err := connectOpts(t, opts, b.addr); err != nil || isTLS {
				t.Errorf("sasl_plaintext: TLS %v (error %v), want a connection without TLS", isTLS, err)
			}
		})
	}
}

// UT-15 (Spec 7.9 trust rule, M5 Q-49): ssl.ca.location adds its CAs to the
// pool of the system roots and the CAs of the client HTTPS options; a
// broker of either CA passes the handshake, a broker of a third CA does not.
func TestTrustAddsToClientHTTPS(t *testing.T) {
	one, two := newPKI(t), newPKI(t) // two separate CAs
	g := map[string]string{"bootstrap.servers": "b:9093", "security.protocol": "ssl", "ssl.ca.location": two.caPath}
	opts, err := Build(kafkaCfg(g, nil), config.KafkaSecrets{}, Options{ClientHTTPS: &config.ClientHTTPSConfig{CA: []string{string(one.caPEM)}}})
	if err != nil {
		t.Fatal(err)
	}
	cl := newClient(t, opts)
	for name, p := range map[string]*testPKI{"client HTTPS CA": one, "ssl.ca.location": two} {
		b := newBroker(t, &tls.Config{Certificates: []tls.Certificate{p.serverCert(t)}})
		if _, err := connect(t, cl, b.addr); err != nil {
			t.Errorf("a broker of the %s is not trusted: %v", name, err)
		}
	}
	third := newBroker(t, &tls.Config{Certificates: []tls.Certificate{newPKI(t).serverCert(t)}})
	if _, err := connect(t, cl, third.addr); err == nil {
		t.Error("a broker of a third CA passed: verification is off")
	}
}
