package rolebase

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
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
	w io.Writer

	mu      sync.RWMutex
	secrets [][]byte // longest first
}

// NewRedactWriter returns a writer that redacts secrets before it writes to w.
func NewRedactWriter(w io.Writer, secrets ...string) *RedactWriter {
	r := &RedactWriter{w: w}
	r.Add(secrets...)
	return r
}

// Add adds known secrets, for example the secret files of the role at start.
// A value shorter than 8 bytes is ignored.
func (r *RedactWriter) Add(secrets ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range secrets {
		if len(s) < minSecretLen {
			continue
		}
		forms := [][]byte{[]byte(s)}
		if esc, err := json.Marshal(s); err == nil {
			if e := esc[1 : len(esc)-1]; !bytes.Equal(e, forms[0]) {
				forms = append(forms, e)
			}
		}
		for _, f := range forms {
			if !slices.ContainsFunc(r.secrets, func(b []byte) bool { return bytes.Equal(b, f) }) {
				r.secrets = append(r.secrets, f)
			}
		}
	}
	slices.SortFunc(r.secrets, func(a, b []byte) int { return len(b) - len(a) })
}

// Write implements io.Writer.
func (r *RedactWriter) Write(p []byte) (int, error) {
	r.mu.RLock()
	out := p
	for _, s := range r.secrets {
		if bytes.Contains(out, s) {
			out = bytes.ReplaceAll(out, s, []byte(Redacted))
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
// of the controller.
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
	for _, ts := range s.Tenants {
		if ts == nil {
			continue
		}
		add(ts.PrivateKey, ts.Npmrc)
		for _, hr := range ts.HostRules {
			out = append(out, hr.Token, hr.Password)
		}
		for _, v := range ts.Secrets {
			out = append(out, v)
		}
		for _, l := range ts.JobEnv {
			add(l.Value)
		}
	}
	for _, rules := range s.RuleHostRules {
		for _, hr := range rules {
			out = append(out, hr.Token, hr.Password)
		}
	}
	return out
}

// DevModeWarnEvery is the interval of the dev mode warning: "The process
// logs one warning each minute" (Spec 9.3, PLUMBLINE_DEV_MODE).
const DevModeWarnEvery = time.Minute
