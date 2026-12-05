package config

import (
	"crypto/subtle"
	"regexp"
	"strings"
)

// s3ExampleKey is the public example credential that CHK-26 refuses as an
// S3 key file value (Spec 11.3.2: "example minioadmin"; EE-099).
const s3ExampleKey = "minioadmin"

// s3PrefixSegmentRE is the form of one prefix segment of logStore.s3.url
// (Design choice: M3 Q-76).
var s3PrefixSegmentRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// CHK-26 (Design choice: M3 Q-76, Q-78 until the Spec 9.8 text lands). Role
// api with logStore.type: s3:
//   - neither S3 key file value is minioadmin (constant-time compare; the
//     message never holds the value). The check mode without secret files
//     skips this part, as CHK-21 does;
//   - logStore.s3.region is set when logStore.s3.endpoint is empty (with an
//     endpoint and no region, the store signs with us-east-1);
//   - each prefix segment of logStore.s3.url matches ^[A-Za-z0-9._-]+$, is
//     not . or .., and no segment is empty (a trailing / is trimmed).
//
// The url type of logStore.s3.endpoint already refuses http:// without
// PLUMBLINE_DEV_MODE (Spec 9.3).
func chk26(in *checkInput) []Problem {
	s3 := in.cfg.LogStore.S3
	if in.cfg.LogStore.Type != "s3" {
		return nil
	}
	var out []Problem
	for _, f := range []struct {
		key  string
		path Path
	}{
		{"logStore.s3.accessKeyIdFile", s3.AccessKeyIDFile},
		{"logStore.s3.secretAccessKeyFile", s3.SecretAccessKeyFile},
	} {
		v, ok := in.files[string(f.path)]
		if !ok {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(v)), []byte(s3ExampleKey)) == 1 {
			out = append(out, problem(f.key, "is the public example value of the S3 documentation; use a real key (Spec 11.3.2)"))
		}
	}
	if s3.Region == "" && s3.Endpoint == "" {
		out = append(out, problem("logStore.s3.region", "is required when logStore.s3.endpoint is empty"))
	}
	if prefix, ok := S3URLPrefix(s3.URL); ok && prefix != "" {
		if msg := s3PrefixProblem(prefix); msg != "" {
			out = append(out, problem("logStore.s3.url", "%s", msg))
		}
	}
	return out
}

// s3PrefixProblem returns the message for the first bad segment of prefix,
// or "".
func s3PrefixProblem(prefix string) string {
	for _, seg := range strings.Split(prefix, "/") {
		switch {
		case seg == "":
			return "the prefix has an empty segment"
		case seg == "." || seg == "..":
			return "the prefix segment " + seg + " is not allowed"
		case !s3PrefixSegmentRE.MatchString(seg):
			return "each prefix segment must match ^[A-Za-z0-9._-]+$"
		}
	}
	return ""
}

// S3URLPrefix returns the prefix of an s3://<bucket>/<prefix> value without
// the separator after the bucket and without a trailing /. ok is false when
// the value does not start with s3://. A value without a prefix gives "".
func S3URLPrefix(u string) (prefix string, ok bool) {
	rest, ok := strings.CutPrefix(u, "s3://")
	if !ok {
		return "", false
	}
	_, prefix, _ = strings.Cut(rest, "/")
	return strings.TrimSuffix(prefix, "/"), true
}
