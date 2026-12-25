package rolebase

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// Redacted replaces each known secret in a component log line: the text that
// the CLI and the stdout capture use (Spec 10.6 rule 5, Spec 5.11).
const Redacted = "**redacted**"

// minSecretLen is the shortest value that the log handler replaces.
//
// Design choice: the wrapper and the stdout capture skip values shorter than
// 8 characters, because they match normal text (Spec 5.3.4, CHK-21); the
// component log uses the same bound.
const minSecretLen = 8

// RedactWriter writes component log lines and replaces the exact bytes of
// each known secret with Redacted (Spec 10.6 rule 5). The JSON handler
// writes one line for each Write, so a secret never spans two writes. It
// also replaces the JSON-escaped form of each secret, because the JSON
// handler escapes quotes, back slashes and control characters.
type RedactWriter struct {
	w   io.Writer
	now func() time.Time

	mu      sync.RWMutex
	secrets []redactForm // longest first
}

// redactForm is one byte form of a secret. until is the end of a secret of
// AddFor; the zero time keeps the form for the life of the process.
type redactForm struct {
	b     []byte
	until time.Time
}

// NewRedactWriter returns a writer that redacts secrets before it writes to w.
func NewRedactWriter(w io.Writer, secrets ...string) *RedactWriter {
	r := &RedactWriter{w: w, now: time.Now}
	r.Add(secrets...)
	return r
}

// Add adds known secrets, for example the secret files of the role at start.
// A value shorter than 8 bytes is ignored.
func (r *RedactWriter) Add(secrets ...string) { r.add(time.Time{}, secrets) }

// AddFor adds secrets that live for at most ttl, for example the tokens
// that the controller mints for a job (D-8): after ttl the token is expired
// or revoked, and the writer forgets it, so the list does not grow with each
// job. A value shorter than 8 bytes is ignored.
//
// Design choice: the controller makes tokens for each job for the life of
// the process; a time bound keeps the work of each Write small.
func (r *RedactWriter) AddFor(ttl time.Duration, secrets ...string) {
	r.add(r.now().Add(ttl), secrets)
}

func (r *RedactWriter) add(until time.Time, secrets []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.secrets = slices.DeleteFunc(r.secrets, func(f redactForm) bool { return f.expired(now) })
	for _, s := range secrets {
		if len(s) < minSecretLen {
			continue
		}
		for _, f := range secretForms(s) {
			i := slices.IndexFunc(r.secrets, func(x redactForm) bool { return bytes.Equal(x.b, f) })
			switch {
			case i < 0:
				r.secrets = append(r.secrets, redactForm{b: f, until: until})
			case r.secrets[i].until.IsZero() || until.IsZero():
				r.secrets[i].until = time.Time{} // a permanent secret stays permanent
			case until.After(r.secrets[i].until):
				r.secrets[i].until = until
			}
		}
	}
	slices.SortFunc(r.secrets, func(a, b redactForm) int { return len(b.b) - len(a.b) })
}

// secretForms returns the byte forms in which a log line can hold s (Spec
// 10.6 rule 5): the raw bytes; the JSON string form that the slog JSON
// handler writes (no HTML escaping); the form of json.Marshal (HTML
// escaping, for a value that a handler marshals itself); and the quoted
// form of the slog text handler (strconv.Quote). Each form is given once.
func secretForms(s string) [][]byte {
	forms := [][]byte{[]byte(s)}
	addForm := func(f []byte) {
		if len(f) > 0 && !slices.ContainsFunc(forms, func(x []byte) bool { return bytes.Equal(x, f) }) {
			forms = append(forms, f)
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err == nil {
		e := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
		addForm(slices.Clone(e[1 : len(e)-1]))
	}
	if esc, err := json.Marshal(s); err == nil {
		addForm(esc[1 : len(esc)-1])
	}
	q := strconv.Quote(s)
	addForm([]byte(q[1 : len(q)-1]))
	return forms
}

func (f redactForm) expired(now time.Time) bool { return !f.until.IsZero() && !now.Before(f.until) }

// Write implements io.Writer.
func (r *RedactWriter) Write(p []byte) (int, error) {
	r.mu.RLock()
	now := r.now()
	out := p
	for _, s := range r.secrets {
		if !s.expired(now) && bytes.Contains(out, s.b) {
			out = bytes.ReplaceAll(out, s.b, []byte(Redacted))
		}
	}
	r.mu.RUnlock()
	if _, err := r.w.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

// LogOptions are the settings of the component log (Spec 10.6).
type LogOptions struct {
	Role    config.Role
	Version string
	Replica string // the Pod name
	Level   string // PLUMBLINE_LOG_LEVEL: debug, info, warn or error; default info
	Format  string // PLUMBLINE_LOG_FORMAT: json or text; default json
}

// ParseLevel returns the slog level of PLUMBLINE_LOG_LEVEL; an unknown or
// empty value gives info (the config load refuses other values).
func ParseLevel(s string) slog.Level {
	switch s {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	}
	return slog.LevelInfo
}

// NewLogger returns the component logger of a role (Spec 10.6, a port of
// prototype:internal/app/app.go:L70-L85, OD-1): one JSON line for each record
// on w, with time (UTC), level, msg, role, version and replica (rule 2). w is
// normally a RedactWriter over stdout.
func NewLogger(w io.Writer, o LogOptions) *slog.Logger {
	opts := &slog.HandlerOptions{
		Level: ParseLevel(o.Level),
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey && a.Value.Kind() == slog.KindTime {
				a.Value = slog.TimeValue(a.Value.Time().UTC())
			}
			return a
		},
	}
	var h slog.Handler
	if o.Format == "text" {
		h = slog.NewTextHandler(w, opts)
	} else {
		h = slog.NewJSONHandler(w, opts)
	}
	return slog.New(h).With("role", string(o.Role), "version", o.Version, "replica", o.Replica)
}

// SecretValues returns the values of the secret files that the role read
// (Spec 10.6 rule 5: "the secret files of the role"): the Secret fields of
// config.Secrets, each line of a file with two lines, and the tenant values
// of the controller: each host-rule token, password and httpsPrivateKey
// (Spec 9.8 CHK-21) and each value of renovateSecretsFile and jobEnvFile.
// A tenant value with more than one line also gives each non-empty line
// with a trailing CR removed, the split of the job Secret key redact
// (Spec 5.3.4).
//
// Design choice: the GitHub App key is parsed at load and its PEM text is
// not kept, so it is not in the list; the key never goes into a log line.
func SecretValues(s config.Secrets) []string {
	var out []string
	add := func(vs ...config.Secret) {
		for _, v := range vs {
			if v.IsZero() {
				continue
			}
			out = append(out, v.Value())
			if lines := v.Lines(); len(lines) > 1 {
				out = append(out, lines...)
			}
		}
	}
	add(s.WebhookSecret, s.APIServerSecret, s.SessionKey, s.EncryptionKey, s.OIDCClientSecret,
		s.GitHubOAuthClientSecret, s.ValkeyAdminPassword, s.DepotHTTPAdminToken, s.MergeConfidenceKey,
		s.S3AccessKeyID, s.S3SecretAccessKey, s.EventsHTTPHMACSecret, s.GitHubComToken, s.GitLabPAT,
		s.BitbucketPAT, s.WebhookAdminToken)
	// Spec 7.9 and Spec 10.6 rule 5 (M5 CFG-3): each Kafka value given as
	// file:// or base64:// and each secret Kafka key of the api role.
	add(s.Kafka.SecretValues()...)
	addText := func(vs ...string) {
		for _, v := range vs {
			if v == "" {
				continue
			}
			out = append(out, v)
			if !strings.Contains(v, "\n") {
				continue
			}
			for _, line := range strings.Split(v, "\n") {
				if line = strings.TrimSuffix(line, "\r"); line != "" {
					out = append(out, line)
				}
			}
		}
	}
	hostRules := func(rules []config.HostRule) {
		for _, hr := range rules {
			addText(hr.Token, hr.Password, hr.HTTPSPrivateKey)
		}
	}
	for _, ts := range s.Tenants {
		if ts == nil {
			continue
		}
		add(ts.PrivateKey, ts.Npmrc)
		hostRules(ts.HostRules)
		for _, v := range ts.Secrets {
			addText(v)
		}
		for _, l := range ts.JobEnv {
			add(l.Value)
		}
	}
	for _, rules := range s.RuleHostRules {
		hostRules(rules)
	}
	return out
}

// DevModeWarnEvery is the interval of the dev mode warning: "The process
// logs one warning each minute" (Spec 9.3, PLUMBLINE_DEV_MODE).
const DevModeWarnEvery = time.Minute
