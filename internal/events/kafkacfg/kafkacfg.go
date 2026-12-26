// Package kafkacfg maps the two Kafka maps of the configuration
// (events.kafka.producerGlobalConfig and events.kafka.topicConfig) to the
// options of the franz-go client of the kafka sink (Spec 7.9 "Kafka sink",
// EE-194). The key table is config.KafkaKeys: the same table serves the
// check CHK-15 (Spec 9.8), so the check and the option map cannot differ.
package kafkacfg

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl"
	"github.com/twmb/franz-go/pkg/sasl/plain"
	"github.com/twmb/franz-go/pkg/sasl/scram"
	"github.com/youmark/pkcs8"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/server"
)

// The prefixes of the YAML paths of the two maps, for the errors.
const (
	globalPath = "events.kafka.producerGlobalConfig"
	topicPath  = "events.kafka.topicConfig"
)

// The librdkafka defaults that Plumbline sets explicitly on the franz-go
// client for an absent key (Spec 7.9 "Kafka option rules": librdkafka
// CONFIGURATION.md at commit 6d8ce88). client.id has the Plumbline default.
const (
	DefaultClientID       = "plumbline"
	DefaultProtocol       = "plaintext"
	DefaultCompression    = "none"
	DefaultIdempotence    = false
	DefaultLinger         = 5 * time.Millisecond
	DefaultAcks           = -1
	DefaultMessageTimeout = 300000 * time.Millisecond
	maxMessageTimeoutMs   = math.MaxInt32
)

// Settings are the parsed values of the two maps, with the defaults of
// absent keys. The secret values (sasl.password, ssl.key.password) never
// print: they are config.Secret values.
type Settings struct {
	Brokers                   []string
	ClientID                  string
	Protocol                  string // plaintext, ssl, sasl_plaintext, sasl_ssl
	Mechanism                 string // PLAIN, SCRAM-SHA-256, SCRAM-SHA-512; "" without SASL
	Username                  string
	Password                  config.Secret
	CALocation                string
	CertLocation, KeyLocation string
	KeyPassword               config.Secret
	// Compression is the codec of the batches: the topic value, unless it
	// is inherit, else the global value.
	Compression    string
	Idempotence    bool
	Linger         time.Duration
	Acks           int
	MessageTimeout time.Duration // 0: no record timeout
	Topic          string
}

// Options are the inputs of the TLS dialer that are not in the maps.
type Options struct {
	// ClientHTTPS is the client HTTPS configuration of the role (Spec
	// 11.8.3): without ssl.ca.location the TLS client trusts the system
	// roots and its CAs; ssl.ca.location adds to that pool (Spec 7.9 trust
	// rule). A ca file is read again when it changes (Spec 11.8.5 rule 3).
	// nil: the system roots.
	ClientHTTPS *config.ClientHTTPSConfig
	// ReadFile reads the ssl.*.location files at the start (Spec 7.9: a new
	// certificate needs a restart). nil: os.ReadFile.
	ReadFile func(string) ([]byte, error)
	// Log gets the error of a ca file of ClientHTTPS that does not load
	// again; the dialer keeps the last good roots (Spec 11.8.2). nil logs
	// nothing.
	Log *slog.Logger
}

// Build parses the two maps and returns the franz-go options of the kafka
// sink (Spec 7.9). s holds the values after the resolution of file:// and
// base64:// (config.Secrets.Kafka); a key that s does not hold takes the
// plain value of cfg. Each error names the key and never shows a value.
func Build(cfg config.EventsKafka, s config.KafkaSecrets, o Options) ([]kgo.Opt, error) {
	st, err := Parse(cfg, s)
	if err != nil {
		return nil, err
	}
	return st.Opts(o)
}

// entry is one key of a map with its resolved value.
type entry struct {
	key   config.KafkaKey
	path  string // the YAML path of the key as written
	value string
}

// Parse checks the two maps and returns the settings (Spec 7.9 key tables
// and option rules).
func Parse(cfg config.EventsKafka, s config.KafkaSecrets) (Settings, error) {
	g, err := collect(globalPath, false, cfg.ProducerGlobalConfig, s.Global)
	if err != nil {
		return Settings{}, err
	}
	t, err := collect(topicPath, true, cfg.TopicConfig, s.Topic)
	if err != nil {
		return Settings{}, err
	}
	st := Settings{
		ClientID:       DefaultClientID,
		Protocol:       DefaultProtocol,
		Compression:    DefaultCompression,
		Idempotence:    DefaultIdempotence,
		Linger:         DefaultLinger,
		Acks:           DefaultAcks,
		MessageTimeout: DefaultMessageTimeout,
		Topic:          cfg.Topic,
	}
	if st.Topic == "" {
		st.Topic = "plumbline-events" // Spec 7.9 default of events.kafka.topic
	}
	var errs []error
	fail := func(e entry, format string, a ...any) {
		errs = append(errs, fmt.Errorf("%s: %s", e.path, fmt.Sprintf(format, a...)))
	}
	topicCompression := "inherit"
	var acksEntry, idemEntry *entry
	for _, e := range append(g, t...) {
		v := e.value
		switch e.key.Name {
		case "metadata.broker.list":
			brokers, ok := parseBrokers(v)
			if !ok {
				fail(e, "must be a comma-separated list of host or host:port")
				continue
			}
			st.Brokers = brokers
		case "client.id":
			if v == "" {
				fail(e, "must not be empty")
				continue
			}
			st.ClientID = v
		case "security.protocol":
			if !slices.Contains([]string{"plaintext", "ssl", "sasl_plaintext", "sasl_ssl"}, v) {
				fail(e, "must be plaintext, ssl, sasl_plaintext or sasl_ssl")
				continue
			}
			st.Protocol = v
		case "sasl.mechanisms":
			if !slices.Contains([]string{"PLAIN", "SCRAM-SHA-256", "SCRAM-SHA-512"}, v) {
				fail(e, "must be PLAIN, SCRAM-SHA-256 or SCRAM-SHA-512 (GSSAPI and OAUTHBEARER are not supported)")
				continue
			}
			st.Mechanism = v
		case "sasl.username":
			st.Username = v
		case "sasl.password":
			st.Password = config.NewSecret(v)
		case "ssl.ca.location", "ssl.certificate.location", "ssl.key.location":
			if !strings.HasPrefix(v, "/") {
				fail(e, "must be a plain absolute path")
				continue
			}
			switch e.key.Name {
			case "ssl.ca.location":
				st.CALocation = v
			case "ssl.certificate.location":
				st.CertLocation = v
			default:
				st.KeyLocation = v
			}
		case "ssl.key.password":
			st.KeyPassword = config.NewSecret(v)
		case "compression.codec":
			allowed := []string{"none", "gzip", "snappy", "lz4", "zstd"}
			if e.key.Topic {
				allowed = append(allowed, "inherit")
			}
			if !slices.Contains(allowed, v) {
				fail(e, "must be one of %s", strings.Join(allowed, ", "))
				continue
			}
			if e.key.Topic {
				topicCompression = v
			} else {
				st.Compression = v
			}
		case "enable.idempotence":
			b, ok := parseBool(v)
			if !ok {
				fail(e, "must be true or false")
				continue
			}
			st.Idempotence = b
			idemEntry = &e
		case "queue.buffering.max.ms":
			// The parser of CHK-15 (Spec 7.9: one table, the two cannot differ).
			d, ok := config.KafkaLingerMs(v)
			if !ok {
				fail(e, "must be a number from 0 to %d", config.KafkaLingerMaxMs)
				continue
			}
			st.Linger = d
		case "request.required.acks":
			n, err := strconv.Atoi(v)
			if err != nil || n < -1 || n > 1 {
				fail(e, "must be -1, 0 or 1")
				continue
			}
			st.Acks = n
			acksEntry = &e
		case "message.timeout.ms":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 || n > maxMessageTimeoutMs {
				fail(e, "must be an integer from 0 to %d", int64(maxMessageTimeoutMs))
				continue
			}
			st.MessageTimeout = time.Duration(n) * time.Millisecond
		}
	}
	if topicCompression != "inherit" {
		st.Compression = topicCompression
	}
	if len(errs) > 0 {
		return Settings{}, errors.Join(errs...)
	}
	if err := st.crossChecks(g, idemEntry, acksEntry); err != nil {
		return Settings{}, err
	}
	return st, nil
}

// crossChecks are the rules between keys (Spec 7.9 option rules, M5 Q-51).
func (st Settings) crossChecks(g []entry, idem, acks *entry) error {
	var errs []error
	if len(st.Brokers) == 0 {
		errs = append(errs, fmt.Errorf("%s: the sink kafka needs metadata.broker.list or bootstrap.servers", globalPath))
	}
	if st.Idempotence && st.Acks != -1 {
		ip, ap := globalPath+".enable.idempotence", topicPath+".request.required.acks"
		if idem != nil {
			ip = idem.path
		}
		if acks != nil {
			ap = acks.path
		}
		errs = append(errs, fmt.Errorf("%s: true needs %s -1 (all)", ip, ap))
	}
	sasled := strings.HasPrefix(st.Protocol, "sasl_")
	tlsOn := st.Protocol == "ssl" || st.Protocol == "sasl_ssl"
	// Spec 9.8 CHK-15: ssl.* keys are refused with plaintext only; with
	// sasl_plaintext they are ignored, as in librdkafka (EE-197), and the
	// pair rules below hold only with TLS (M5 review chk15-sasl-plaintext-ssl).
	for _, e := range g {
		switch {
		case strings.HasPrefix(e.key.Name, "sasl.") && !sasled:
			errs = append(errs, fmt.Errorf("%s: needs security.protocol sasl_plaintext or sasl_ssl", e.path))
		case strings.HasPrefix(e.key.Name, "ssl.") && st.Protocol == "plaintext":
			errs = append(errs, fmt.Errorf("%s: needs security.protocol ssl or sasl_ssl", e.path))
		}
	}
	if sasled {
		for _, need := range []struct {
			key string
			ok  bool
		}{{"sasl.mechanisms", st.Mechanism != ""}, {"sasl.username", st.Username != ""}, {"sasl.password", !st.Password.IsZero()}} {
			if !need.ok {
				errs = append(errs, fmt.Errorf("%s.%s: security.protocol %s needs the key", globalPath, need.key, st.Protocol))
			}
		}
	}
	if tlsOn && (st.CertLocation == "") != (st.KeyLocation == "") {
		errs = append(errs, fmt.Errorf("%s: ssl.certificate.location and ssl.key.location must be set together", globalPath))
	}
	if tlsOn && !st.KeyPassword.IsZero() && st.KeyLocation == "" {
		errs = append(errs, fmt.Errorf("%s.ssl.key.password: needs ssl.key.location", globalPath))
	}
	return errors.Join(errs...)
}

// collect returns the entries of one map in the order of config.KafkaKeys
// with their resolved values. It refuses an unknown key, a key and its
// alias both set, a location key with file:// or base64://, and a file://
// or base64:// value that has no resolved value.
func collect(path string, topic bool, raw map[string]string, resolved map[string]config.Secret) ([]entry, error) {
	var errs []error
	byName := map[string]string{} // KafkaKey name -> key as written
	for _, k := range sortedKeys(raw) {
		key, ok := config.LookupKafkaKey(topic, k)
		if !ok {
			errs = append(errs, fmt.Errorf("%s.%s: the key is not a mapped librdkafka key (EE-194)", path, k))
			continue
		}
		if prev, dup := byName[key.Name]; dup {
			errs = append(errs, fmt.Errorf("%s: %s and %s are the same key; set only one", path, prev, k))
			continue
		}
		byName[key.Name] = k
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	var out []entry
	for _, key := range config.KafkaKeys {
		if key.Topic != topic {
			continue
		}
		k, ok := byName[key.Name]
		if !ok {
			continue
		}
		p := path + "." + k
		v := raw[k]
		if key.Location && isReference(v) {
			errs = append(errs, fmt.Errorf("%s: takes a plain absolute path; file:// and base64:// are refused here", p))
			continue
		}
		// A resolved value is used as it is, also when its text starts with
		// file:// or base64:// (a file content or a decoded value is not a
		// reference again; M5 review m5s4 kafkacfg-resolved-reference).
		if r, ok := resolved[k]; ok && !key.Location {
			v = r.Value()
		} else if isReference(v) {
			errs = append(errs, fmt.Errorf("%s: the file:// or base64:// value is not resolved", p))
			continue
		}
		if key.Secret && !strings.HasPrefix(raw[k], "file://") {
			errs = append(errs, fmt.Errorf("%s: must be a file:// value, because the ConfigMap is not secret", p))
			continue
		}
		out = append(out, entry{key: key, path: p, value: v})
	}
	return out, errors.Join(errs...)
}

func isReference(v string) bool {
	return strings.HasPrefix(v, "file://") || strings.HasPrefix(v, "base64://")
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// parseBrokers splits a comma-separated host or host:port list with the
// rule of CHK-15 (config.KafkaBrokers): a broker without a port gets the
// port 9092 (Spec 7.9).
func parseBrokers(v string) ([]string, bool) { return config.KafkaBrokers(v) }

func parseBool(v string) (bool, bool) {
	switch v {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// Opts returns the franz-go options of the settings. The client never
// creates a topic (Spec 7.9: AllowAutoTopicCreation is not set).
func (st Settings) Opts(o Options) ([]kgo.Opt, error) {
	opts := []kgo.Opt{
		kgo.SeedBrokers(st.Brokers...),
		kgo.ClientID(st.ClientID),
		kgo.DefaultProduceTopic(st.Topic),
		kgo.ProducerBatchCompression(codec(st.Compression)),
		kgo.ProducerLinger(st.Linger),
		kgo.RequiredAcks(acks(st.Acks)),
	}
	if st.Idempotence {
		// The records of a call end with the deadline of the call (Spec 7.9
		// "Kafka option rules", Defaults). Without this option, franz-go
		// keeps a record whose request went out until the broker answers,
		// and each new send of the batch adds its records (Spec 10.2.3). Such
		// a record can still arrive later, a duplicate that U-25 allows.
		opts = append(opts, kgo.AllowIdempotentProduceCancellation())
	} else {
		opts = append(opts, kgo.DisableIdempotentWrite())
	}
	if st.MessageTimeout > 0 {
		opts = append(opts, kgo.RecordDeliveryTimeout(st.MessageTimeout))
	}
	if st.Protocol == "ssl" || st.Protocol == "sasl_ssl" {
		d, err := st.tlsDialer(o)
		if err != nil {
			return nil, err
		}
		// kgo.Dialer, not kgo.DialTLSConfig: franz-go clones a fixed
		// tls.Config at each dial, so its roots would never change (Spec
		// 11.8.5 rule 3). franz-go refuses both options together.
		opts = append(opts, kgo.Dialer(d.DialContext))
	}
	if m := st.mechanism(); m != nil {
		opts = append(opts, kgo.SASL(m))
	}
	return opts, nil
}

func codec(name string) kgo.CompressionCodec {
	switch name {
	case "gzip":
		return kgo.GzipCompression()
	case "snappy":
		return kgo.SnappyCompression()
	case "lz4":
		return kgo.Lz4Compression()
	case "zstd":
		return kgo.ZstdCompression()
	}
	return kgo.NoCompression()
}

func acks(n int) kgo.Acks {
	switch n {
	case 0:
		return kgo.NoAck()
	case 1:
		return kgo.LeaderAck()
	}
	return kgo.AllISRAcks()
}

func (st Settings) mechanism() sasl.Mechanism {
	user, pass := st.Username, st.Password.Value()
	switch st.Mechanism {
	case "PLAIN":
		return plain.Auth{User: user, Pass: pass}.AsMechanism()
	case "SCRAM-SHA-256":
		return scram.Auth{User: user, Pass: pass}.AsSha256Mechanism()
	case "SCRAM-SHA-512":
		return scram.Auth{User: user, Pass: pass}.AsSha512Mechanism()
	}
	return nil
}

// dialTimeout bounds the TCP connect of one broker connection: the default
// dial timeout of franz-go (10 s), which kgo.Dialer replaces.
const dialTimeout = 10 * time.Second

// tlsDialer dials the brokers with TLS (Spec 7.9 "Kafka option rules"): TLS
// 1.2 or newer, the client certificate of ssl.certificate.location and
// ssl.key.location, and as roots the system roots and the CAs of the client
// HTTPS options (Spec 11.8.3) plus the CAs of ssl.ca.location. Each dial
// takes the current roots of the client HTTPS options, so a changed ca file
// applies to the next broker connection without a restart, as for each other
// outbound TLS client of the role (Spec 11.8.5 rule 3). The ssl.*.location
// files are read once at the start: a new certificate there needs a restart
// (Spec 7.9 "Location keys", ADR-016).
//
// Design choice: the client certificate of the client HTTPS options is
// not used for Kafka; the spec names only its trust for this client, and a
// broker certificate is set with the ssl.* keys.
type tlsDialer struct {
	base  *tls.Config           // MinVersion and the client certificate; never changed
	roots func() *x509.CertPool // the current roots of the client HTTPS options; nil: the system roots
	extra []byte                // the PEM of ssl.ca.location; nil without the key
	net   *net.Dialer

	mu   sync.Mutex
	from *x509.CertPool // the roots that pool was built from
	pool *x509.CertPool // from plus extra; nil before the first build
}

// tlsDialer reads the files of the ssl.* keys and the client HTTPS options.
// Each error names the key and never shows a value.
func (st Settings) tlsDialer(o Options) (*tlsDialer, error) {
	read := o.ReadFile
	if read == nil {
		read = os.ReadFile
	}
	roots, err := server.ClientRoots(o.ClientHTTPS, o.Log)
	if err != nil {
		return nil, fmt.Errorf("the client HTTPS options: %w", err)
	}
	d := &tlsDialer{base: &tls.Config{MinVersion: tls.VersionTLS12}, roots: roots, net: &net.Dialer{Timeout: dialTimeout}}
	if st.CALocation != "" {
		pem, err := read(st.CALocation)
		if err != nil {
			return nil, fmt.Errorf("%s.ssl.ca.location: cannot read the file", globalPath)
		}
		if !x509.NewCertPool().AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%s.ssl.ca.location: the file has no PEM certificate", globalPath)
		}
		d.extra = pem
	}
	if st.CertLocation != "" {
		cert, err := read(st.CertLocation)
		if err != nil {
			return nil, fmt.Errorf("%s.ssl.certificate.location: cannot read the file", globalPath)
		}
		key, err := read(st.KeyLocation)
		if err != nil {
			return nil, fmt.Errorf("%s.ssl.key.location: cannot read the file", globalPath)
		}
		pair, err := KeyPair(cert, key, st.KeyPassword)
		if err != nil {
			return nil, err
		}
		d.base.Certificates = []tls.Certificate{pair}
	}
	return d, nil
}

// rootCAs returns the roots of a dial: the current roots of the client
// HTTPS options, with the CAs of ssl.ca.location added. The merged pool is
// built again only when the roots of the client HTTPS options changed.
func (d *tlsDialer) rootCAs() *x509.CertPool {
	cur := d.roots()
	if d.extra == nil {
		return cur // nil: the system roots
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pool != nil && cur == d.from {
		return d.pool
	}
	var pool *x509.CertPool
	if cur != nil {
		pool = cur.Clone()
	} else if sys, err := x509.SystemCertPool(); err == nil && sys != nil {
		pool = sys
	} else {
		pool = x509.NewCertPool()
	}
	pool.AppendCertsFromPEM(d.extra) // checked at the start
	d.from, d.pool = cur, pool
	return pool
}

// DialContext is the dial function of the client (kgo.Dialer): the TLS
// handshake with the current roots, and the server name from the broker
// address, as franz-go does for kgo.DialTLSConfig. Verification is always on
// (EE-235).
func (d *tlsDialer) DialContext(ctx context.Context, network, host string) (net.Conn, error) {
	name, _, err := net.SplitHostPort(host)
	if err != nil {
		return nil, fmt.Errorf("unable to split host:port for dialing: %w", err)
	}
	tc := d.base.Clone()
	tc.RootCAs = d.rootCAs()
	tc.ServerName = name
	return (&tls.Dialer{NetDialer: d.net, Config: tc}).DialContext(ctx, network, host)
}

// KeyPair loads the client certificate and its key. An encrypted key needs
// password: a legacy encrypted PEM key (DEK-Info) or an encrypted PKCS#8
// key ("ENCRYPTED PRIVATE KEY", PBES2 with PBKDF2 and AES-CBC). A wrong
// password, or an encrypted key without a password, is an error that names
// ssl.key.location and never shows a value (Spec 7.9 key password rule;
// M5 Q-48).
func KeyPair(certPEM, keyPEM []byte, password config.Secret) (tls.Certificate, error) {
	keyErr := func(reason string) error {
		return fmt.Errorf("%s.ssl.key.location: %s", globalPath, reason)
	}
	var block *pem.Block
	for rest := keyPEM; ; {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if strings.HasSuffix(b.Type, "PRIVATE KEY") {
			block = b
			break
		}
	}
	if block == nil {
		return tls.Certificate{}, keyErr("the file has no PEM private key")
	}
	plainKey := keyPEM
	//nolint:staticcheck // Spec 7.9: legacy PEM encryption (DEK-Info) is supported, as librdkafka does.
	legacy := x509.IsEncryptedPEMBlock(block)
	switch {
	case legacy || block.Type == "ENCRYPTED PRIVATE KEY":
		if password.IsZero() {
			return tls.Certificate{}, keyErr("the key is encrypted; set ssl.key.password")
		}
		var der []byte
		typ := "PRIVATE KEY"
		if legacy {
			d, err := x509.DecryptPEMBlock(block, []byte(password.Value())) //nolint:staticcheck // see above
			if err != nil {
				return tls.Certificate{}, keyErr("the key does not decrypt with ssl.key.password")
			}
			der, typ = d, block.Type
		} else {
			k, err := pkcs8.ParsePKCS8PrivateKey(block.Bytes, []byte(password.Value()))
			if err != nil {
				return tls.Certificate{}, keyErr("the key does not decrypt with ssl.key.password")
			}
			if der, err = x509.MarshalPKCS8PrivateKey(k); err != nil {
				return tls.Certificate{}, keyErr("the key type is not supported")
			}
		}
		plainKey = pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der})
	}
	pair, err := tls.X509KeyPair(certPEM, plainKey)
	if err != nil {
		if legacy {
			// A wrong password of a legacy key can decrypt to bytes that
			// do not parse (the padding check is weak).
			return tls.Certificate{}, keyErr("the key does not decrypt with ssl.key.password, or it does not match the certificate")
		}
		return tls.Certificate{}, keyErr("the certificate and the key do not load as a pair")
	}
	return pair, nil
}
