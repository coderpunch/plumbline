package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"strings"
)

// ServerHTTPSConfig is the accepted subset of the EE ServerHttpsConfig
// (Spec 11.8.2). Another key stops the start; the error names it.
type ServerHTTPSConfig struct {
	BaseConfig *TLSServerOptions           `json:"baseConfig"`
	SNIConfig  map[string]TLSServerOptions `json:"SNIConfig"`
}

// TLSServerOptions are the options of one server certificate (Spec 11.8.2).
// cert, key and ca hold PEM data, a file://<absolute path> value or a
// base64://<data> value.
type TLSServerOptions struct {
	Cert               string `json:"cert"`
	Key                string `json:"key"`
	CA                 string `json:"ca"`
	RequestCert        bool   `json:"requestCert"`
	RejectUnauthorized bool   `json:"rejectUnauthorized"`
	MinVersion         string `json:"minVersion"`
	MaxVersion         string `json:"maxVersion"`
}

// ClientHTTPSConfig is the accepted subset of the EE ClientHttpsOptions
// (Spec 11.8.3).
type ClientHTTPSConfig struct {
	CA                 string `json:"ca"`
	ReplaceSystemCAs   bool   `json:"replaceSystemCAs"`
	Cert               string `json:"cert"`
	Key                string `json:"key"`
	RejectUnauthorized *bool  `json:"rejectUnauthorized"`
}

// ParseServerHTTPSConfig parses and checks a server HTTPS configuration.
// fromEnv is true for PLUMBLINE_SERVER_HTTPS_CONFIG, whose key values must
// be file:// values (Spec 11.8.2).
func ParseServerHTTPSConfig(data []byte, fromEnv bool) (*ServerHTTPSConfig, error) {
	var c ServerHTTPSConfig
	if err := strictJSON(data, &c); err != nil {
		return nil, fmt.Errorf("not a valid ServerHttpsConfig (accepted keys: baseConfig, SNIConfig; cert, key, ca, requestCert, rejectUnauthorized, minVersion, maxVersion): %v", err)
	}
	if c.BaseConfig == nil && len(c.SNIConfig) == 0 {
		return nil, errors.New("needs baseConfig or SNIConfig")
	}
	check := func(name string, o TLSServerOptions) error {
		if o.Cert == "" || o.Key == "" {
			return fmt.Errorf("%s: cert and key are required", name)
		}
		for _, f := range []struct{ k, v string }{{"cert", o.Cert}, {"key", o.Key}, {"ca", o.CA}} {
			if err := checkPEMValue(f.v); err != nil {
				return fmt.Errorf("%s.%s: %v", name, f.k, err)
			}
		}
		if fromEnv && !strings.HasPrefix(o.Key, "file://") {
			return fmt.Errorf("%s.key must be a file:// value in %s", name, EnvServerHTTPSConfig)
		}
		for _, f := range []struct{ k, v string }{{"minVersion", o.MinVersion}, {"maxVersion", o.MaxVersion}} {
			if f.v != "" && f.v != "TLSv1.2" && f.v != "TLSv1.3" {
				return fmt.Errorf("%s.%s must be TLSv1.2 or TLSv1.3", name, f.k)
			}
		}
		if o.RejectUnauthorized && !o.RequestCert {
			return fmt.Errorf("%s: rejectUnauthorized needs requestCert", name)
		}
		return nil
	}
	if c.BaseConfig != nil {
		if err := check("baseConfig", *c.BaseConfig); err != nil {
			return nil, err
		}
	}
	for _, name := range sortedKeys(c.SNIConfig) {
		if err := check("SNIConfig."+name, c.SNIConfig[name]); err != nil {
			return nil, err
		}
	}
	return &c, nil
}

// ParseClientHTTPSConfig parses and checks a client HTTPS configuration
// (Spec 11.8.3). rejectUnauthorized can only be true (EE-235). fromEnv is
// true for PLUMBLINE_CLIENT_HTTPS_CONFIG, whose key value must be a file://
// value: no Pod spec has a secret in env (Spec 11.3.2 rule 1), as for the
// server form (Spec 11.8.2).
func ParseClientHTTPSConfig(data []byte, fromEnv bool) (*ClientHTTPSConfig, error) {
	var c ClientHTTPSConfig
	if err := strictJSON(data, &c); err != nil {
		return nil, fmt.Errorf("not a valid ClientHttpsOptions (accepted keys: ca, replaceSystemCAs, cert, key, rejectUnauthorized): %v", err)
	}
	if c.RejectUnauthorized != nil && !*c.RejectUnauthorized {
		return nil, errors.New("rejectUnauthorized can only be true (EE-235)")
	}
	if (c.Cert == "") != (c.Key == "") {
		return nil, errors.New("cert and key go together")
	}
	if c.ReplaceSystemCAs && c.CA == "" {
		return nil, errors.New("replaceSystemCAs needs ca")
	}
	for _, f := range []struct{ k, v string }{{"ca", c.CA}, {"cert", c.Cert}, {"key", c.Key}} {
		if err := checkPEMValue(f.v); err != nil {
			return nil, fmt.Errorf("%s: %v", f.k, err)
		}
	}
	if fromEnv && c.Key != "" && !strings.HasPrefix(c.Key, "file://") {
		return nil, fmt.Errorf("key must be a file:// value in %s", EnvClientHTTPSConfig)
	}
	return &c, nil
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
