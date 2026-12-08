package config

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
)

// ServerHTTPSConfig is the accepted subset of the EE ServerHttpsConfig
// (Spec 11.8.2). Another key stops the start; the error names it.
// ParseServerHTTPSConfig fills it; the JSON key names are exact.
type ServerHTTPSConfig struct {
	// BaseConfig is the key baseConfig; nil without it.
	BaseConfig *TLSServerOptions
	// SNIConfig is the key SNIConfig: exact DNS names, unique after the
	// change to lower case (Spec 11.8.2).
	SNIConfig map[string]TLSServerOptions
}

// TLSServerOptions are the options of one server certificate (Spec 11.8.2).
// cert, key and each ca value hold PEM data, a file://<absolute path> value
// or a base64://<data> value.
type TLSServerOptions struct {
	Cert string
	Key  string
	// CA is the key ca: one string or an array of strings in the file
	// (Spec 11.8.2); nil without it.
	CA                 []string
	RequestCert        bool
	RejectUnauthorized bool
	MinVersion         string
	MaxVersion         string
}

// ClientHTTPSConfig is the accepted subset of the EE ClientHttpsOptions
// (Spec 11.8.3). ParseClientHTTPSConfig fills it.
type ClientHTTPSConfig struct {
	// CA is the key ca: one string or an array of strings; nil without it.
	CA               []string
	ReplaceSystemCAs bool
	Cert             string
	Key              string
	// RejectUnauthorized is nil without the key; it can only be true
	// (EE-235).
	RejectUnauthorized *bool
}

// The accepted keys, with their exact case (Spec 11.8.2, Spec 11.8.3).
var (
	serverHTTPSKeys = []string{"baseConfig", "SNIConfig"}
	serverTLSKeys   = []string{"cert", "key", "ca", "requestCert", "rejectUnauthorized", "minVersion", "maxVersion"}
	clientHTTPSKeys = []string{"ca", "replaceSystemCAs", "cert", "key", "rejectUnauthorized"}
)

// tlsVersionOrder gives the order of the accepted TLS versions (Spec
// 11.8.2: TLSv1.2 or TLSv1.3).
var tlsVersionOrder = map[string]int{"TLSv1.2": 12, "TLSv1.3": 13}

// ParseServerHTTPSConfig parses and checks a server HTTPS configuration
// (Spec 11.8.2). fromEnv is true for PLUMBLINE_SERVER_HTTPS_CONFIG, whose key
// values must be file:// values. It returns the warnings of the start: one
// for each entry with rejectUnauthorized but without requestCert (Spec
// 11.8.2: no effect, one warning, so that an EE file still works). An error
// names the full path of the key and never holds a value.
func ParseServerHTTPSConfig(data []byte, fromEnv bool) (*ServerHTTPSConfig, []string, error) {
	top, err := objectMembers("", data, true)
	if err != nil {
		return nil, nil, err
	}
	if err := checkKeys("", top, serverHTTPSKeys); err != nil {
		return nil, nil, err
	}
	var (
		c        ServerHTTPSConfig
		warnings []string
	)
	for _, m := range top {
		switch m.key {
		case "baseConfig":
			o, w, err := parseServerOptions("baseConfig", m.value, fromEnv)
			if err != nil {
				return nil, nil, err
			}
			c.BaseConfig, warnings = &o, append(warnings, w...)
		case "SNIConfig":
			names, err := objectMembers("SNIConfig", m.value, false)
			if err != nil {
				return nil, nil, err
			}
			seen := map[string]string{}
			c.SNIConfig = map[string]TLSServerOptions{}
			for _, n := range names {
				p := "SNIConfig." + n.key
				if err := checkSNIName(n.key); err != nil {
					return nil, nil, fmt.Errorf("%s: %v (Spec 11.8.2)", p, err)
				}
				lower := strings.ToLower(n.key)
				if other, dup := seen[lower]; dup {
					return nil, nil, fmt.Errorf("%s: the name is equal to the name %q after the change to lower case (Spec 11.8.2)", p, other)
				}
				seen[lower] = n.key
				o, w, err := parseServerOptions(p, n.value, fromEnv)
				if err != nil {
					return nil, nil, err
				}
				c.SNIConfig[n.key], warnings = o, append(warnings, w...)
			}
		}
	}
	if c.BaseConfig == nil && len(c.SNIConfig) == 0 {
		return nil, nil, errors.New("needs baseConfig or SNIConfig (Spec 11.8.2)")
	}
	return &c, warnings, nil
}

// parseServerOptions reads one entry of baseConfig or SNIConfig.
func parseServerOptions(p string, raw json.RawMessage, fromEnv bool) (TLSServerOptions, []string, error) {
	var o TLSServerOptions
	members, err := objectMembers(p, raw, false)
	if err != nil {
		return o, nil, err
	}
	if err := checkKeys(p, members, serverTLSKeys); err != nil {
		return o, nil, err
	}
	for _, m := range members {
		kp := p + "." + m.key
		switch m.key {
		case "cert":
			err = decodeOneString(kp, m.value, &o.Cert)
		case "key":
			err = decodeOneString(kp, m.value, &o.Key)
		case "ca":
			o.CA, err = decodeCA(kp, m.value)
		case "requestCert":
			err = decodeBool(kp, m.value, &o.RequestCert)
		case "rejectUnauthorized":
			err = decodeBool(kp, m.value, &o.RejectUnauthorized)
		case "minVersion":
			err = decodeOneString(kp, m.value, &o.MinVersion)
		case "maxVersion":
			err = decodeOneString(kp, m.value, &o.MaxVersion)
		}
		if err != nil {
			return o, nil, err
		}
	}
	if o.Cert == "" || o.Key == "" {
		return o, nil, fmt.Errorf("%s: cert and key are required", p)
	}
	for _, f := range []struct{ k, v string }{{"cert", o.Cert}, {"key", o.Key}} {
		if err := checkPEMValue(f.v); err != nil {
			return o, nil, fmt.Errorf("%s.%s: %v", p, f.k, err)
		}
	}
	for i, v := range o.CA {
		if err := checkPEMValue(v); err != nil {
			return o, nil, fmt.Errorf("%s: %v", caPath(p+".ca", len(o.CA), i), err)
		}
	}
	if fromEnv && !strings.HasPrefix(o.Key, "file://") {
		return o, nil, fmt.Errorf("%s.key must be a file:// value in %s", p, EnvServerHTTPSConfig)
	}
	for _, f := range []struct{ k, v string }{{"minVersion", o.MinVersion}, {"maxVersion", o.MaxVersion}} {
		if _, ok := tlsVersionOrder[f.v]; f.v != "" && !ok {
			return o, nil, fmt.Errorf("%s.%s must be TLSv1.2 or TLSv1.3", p, f.k)
		}
	}
	// Design choice: Spec 11.8.2 names the two versions; a minimum above
	// the maximum gives no handshake at all, so it stops the start.
	if o.MinVersion != "" && o.MaxVersion != "" && tlsVersionOrder[o.MinVersion] > tlsVersionOrder[o.MaxVersion] {
		return o, nil, fmt.Errorf("%s: minVersion %s is above maxVersion %s", p, o.MinVersion, o.MaxVersion)
	}
	var warnings []string
	if o.RejectUnauthorized && !o.RequestCert {
		warnings = append(warnings, fmt.Sprintf("%s: rejectUnauthorized without requestCert has no effect (Spec 11.8.2)", p))
	}
	return o, warnings, nil
}

// ParseClientHTTPSConfig parses and checks a client HTTPS configuration
// (Spec 11.8.3). rejectUnauthorized can only be true (EE-235). fromEnv is
// true for PLUMBLINE_CLIENT_HTTPS_CONFIG, whose key value must be a file://
// value: no Pod spec has a secret in env (Spec 11.3.2 rule 1, Spec 11.8.3).
// The key rules of the file (exact case, ca as a string or an array, no
// other array) are those of Spec 11.8.2.
func ParseClientHTTPSConfig(data []byte, fromEnv bool) (*ClientHTTPSConfig, error) {
	members, err := objectMembers("", data, true)
	if err != nil {
		return nil, err
	}
	if err := checkKeys("", members, clientHTTPSKeys); err != nil {
		return nil, err
	}
	var c ClientHTTPSConfig
	for _, m := range members {
		switch m.key {
		case "ca":
			c.CA, err = decodeCA("ca", m.value)
		case "replaceSystemCAs":
			err = decodeBool(m.key, m.value, &c.ReplaceSystemCAs)
		case "cert":
			err = decodeOneString(m.key, m.value, &c.Cert)
		case "key":
			err = decodeOneString(m.key, m.value, &c.Key)
		case "rejectUnauthorized":
			var b bool
			if err = decodeBool(m.key, m.value, &b); err == nil {
				c.RejectUnauthorized = &b
			}
		}
		if err != nil {
			return nil, err
		}
	}
	if c.RejectUnauthorized != nil && !*c.RejectUnauthorized {
		return nil, errors.New("rejectUnauthorized can only be true (EE-235)")
	}
	if (c.Cert == "") != (c.Key == "") {
		return nil, errors.New("cert and key go together")
	}
	if c.ReplaceSystemCAs && len(c.CA) == 0 {
		return nil, errors.New("replaceSystemCAs needs ca")
	}
	for _, f := range []struct{ k, v string }{{"cert", c.Cert}, {"key", c.Key}} {
		if err := checkPEMValue(f.v); err != nil {
			return nil, fmt.Errorf("%s: %v", f.k, err)
		}
	}
	for i, v := range c.CA {
		if err := checkPEMValue(v); err != nil {
			return nil, fmt.Errorf("%s: %v", caPath("ca", len(c.CA), i), err)
		}
	}
	if fromEnv && c.Key != "" && !strings.HasPrefix(c.Key, "file://") {
		return nil, fmt.Errorf("key must be a file:// value in %s", EnvClientHTTPSConfig)
	}
	return &c, nil
}

// member is one key of a JSON object, in the order of the text.
type member struct {
	key   string
	value json.RawMessage
}

// objectMembers reads a JSON object and keeps the exact key names (Spec
// 11.8.2: a key whose case differs stops the start, which encoding/json
// would accept). A key that occurs twice stops the start. top is true for
// the whole text, which must end after the object. p names the object in
// the error.
func objectMembers(p string, data []byte, top bool) ([]member, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	label := p
	if label == "" {
		label = "the configuration"
	}
	if tok, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("%s: not valid JSON: %v", label, err)
	} else if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("%s: must be a JSON object", label)
	}
	var out []member
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("%s: not valid JSON: %v", label, err)
		}
		key, _ := tok.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, fmt.Errorf("%s: not valid JSON: %v", label, err)
		}
		if seen[key] {
			return nil, fmt.Errorf("%s: the key occurs twice", joinKey(p, key))
		}
		seen[key] = true
		out = append(out, member{key: key, value: v})
	}
	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("%s: not valid JSON: %v", label, err)
	}
	if top {
		if _, err := dec.Token(); err != io.EOF {
			return nil, errors.New("trailing data after the JSON value")
		}
	}
	return out, nil
}

// checkKeys refuses each key that is not in accepted (Spec 11.8.2: "The
// role does not start. The error names the key."). A key that differs from
// an accepted name only in case is refused with the accepted name.
func checkKeys(p string, members []member, accepted []string) error {
	for _, m := range members {
		if slices.Contains(accepted, m.key) {
			continue
		}
		for _, a := range accepted {
			if strings.EqualFold(a, m.key) {
				return fmt.Errorf("%s: the case of the key differs from the accepted key %s (Spec 11.8.2)", joinKey(p, m.key), a)
			}
		}
		return fmt.Errorf("%s: unknown field: Plumbline does not accept this key; the accepted keys are %s (Spec 11.8.2)",
			joinKey(p, m.key), strings.Join(accepted, ", "))
	}
	return nil
}

func joinKey(p, key string) string {
	if p == "" {
		return key
	}
	return p + "." + key
}

// caPath names one value of a ca key in an error.
func caPath(p string, n, i int) string {
	if n == 1 {
		return p
	}
	return fmt.Sprintf("%s[%d]", p, i)
}

// decodeOneString reads a string value; an array stops the start with the
// key named (Spec 11.8.2: cert and key are one string).
func decodeOneString(p string, raw json.RawMessage, out *string) error {
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
		return fmt.Errorf("%s: must be one string; an array is not accepted (Spec 11.8.2)", p)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s: must be a string", p)
	}
	return nil
}

func decodeBool(p string, raw json.RawMessage, out *bool) error {
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s: must be true or false", p)
	}
	return nil
}

// decodeCA reads ca: one PEM string or an array of PEM strings (Spec
// 11.8.2). An empty array or an empty string has no CA and stops the start.
func decodeCA(p string, raw json.RawMessage) ([]string, error) {
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		if one == "" {
			return nil, fmt.Errorf("%s: must not be empty", p)
		}
		return []string{one}, nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err != nil || many == nil {
		return nil, fmt.Errorf("%s: must be a string or an array of strings (Spec 11.8.2)", p)
	}
	if len(many) == 0 {
		return nil, fmt.Errorf("%s: the array is empty", p)
	}
	for i, v := range many {
		if v == "" {
			return nil, fmt.Errorf("%s[%d]: must not be empty", p, i)
		}
	}
	return many, nil
}

// checkSNIName applies the name rule of Spec 11.8.2: an exact DNS name. "*",
// a name with "*" and an empty name stop the start.
func checkSNIName(name string) error {
	switch {
	case name == "":
		return errors.New("an empty server name is not accepted")
	case strings.Contains(name, "*"):
		return errors.New("a wildcard server name is not accepted; use exact DNS names")
	case len(name) > 253:
		return errors.New("a DNS name has at most 253 characters")
	}
	for label := range strings.SplitSeq(name, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return errors.New("not an exact DNS name")
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
				return errors.New("not an exact DNS name")
			}
		}
	}
	return nil
}

// checkPEMValue checks the form of a cert, key or ca value: PEM text,
// file://<absolute path> or base64://<data> (Spec 11.8.2). The error never
// holds the value.
func checkPEMValue(v string) error {
	switch {
	case v == "":
		return nil
	case strings.HasPrefix(v, "file://"):
		if !path.IsAbs(strings.TrimPrefix(v, "file://")) {
			return errors.New("a file:// value needs an absolute path")
		}
	case strings.HasPrefix(v, "base64://"):
		if _, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(v, "base64://")); err != nil {
			return errors.New("the base64:// value is not valid base64")
		}
	case strings.Contains(v, "-----BEGIN "):
	default:
		return errors.New("must be PEM data, a file:// value or a base64:// value")
	}
	return nil
}
