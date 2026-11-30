package jobpod

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/coderpunch/plumbline/internal/config"
)

// Keys of the job Secret (Spec 5.2.5, contract I-01).
const (
	KeyConfig   = "config.json"
	KeyEnv      = "env"
	KeyJobToken = "job-token"
	KeyJobAPI   = "job-api"
	KeyCA       = "ca.crt"
	KeyRedact   = "redact"
	// KeyPresetToken is in the Secret only when the job has a preset token
	// (Spec 5.2.5, Spec 5.5.8).
	KeyPresetToken = "preset-token"
)

// BuildJobSecretData returns the Secret of Spec 5.2.4 for the six keys that
// the job configuration builder made (jobconfig.Files.SecretData, I-01), and
// the key preset-token when the job has a preset token (Spec 5.2.5),
// without the ownerReference: OwnerPatch adds it after the Pod create (Spec
// 5.2.6). It checks each key: config.json is JSON, each env line has a name
// on the wrapper allowlist and no name repeats (Spec 5.3.3), job-token and
// job-api are one line each, ca.crt is not empty (ADR-027), and a
// preset-token is one line that is also a line of redact (Spec 5.5.8).
//
// Design choice: jobconfig is the one source of the env and redact keys,
// because it knows every secret value of the job (Spec 5.2.4); this
// function only checks them and adds the metadata. The values go into data,
// not stringData, so that the object equals what the API server stores and
// returns.
func BuildJobSecretData(jobID, tenant, pool string, data map[string][]byte) (*corev1.Secret, error) {
	if err := validJobID(jobID); err != nil {
		return nil, err
	}
	for k, v := range map[string]string{LabelTenant: tenant, LabelPool: pool} {
		if errs := validation.IsValidLabelValue(v); len(errs) > 0 || v == "" {
			return nil, fmt.Errorf("jobpod: label %s value %q is not valid: %v", k, v, errs)
		}
	}
	keys := []string{KeyConfig, KeyEnv, KeyJobToken, KeyJobAPI, KeyCA, KeyRedact}
	if _, ok := data[KeyPresetToken]; ok {
		keys = append(keys, KeyPresetToken)
	}
	if len(data) != len(keys) {
		return nil, fmt.Errorf("jobpod: the job Secret needs exactly the keys %v and, with a preset token, %s", keys[:6], KeyPresetToken)
	}
	out := make(map[string][]byte, len(keys))
	for _, k := range keys {
		v, ok := data[k]
		if !ok {
			return nil, fmt.Errorf("jobpod: the job Secret has no key %s", k)
		}
		out[k] = append([]byte(nil), v...)
	}
	if !json.Valid(out[KeyConfig]) {
		return nil, fmt.Errorf("jobpod: config.json is not valid JSON")
	}
	if err := checkEnv(out[KeyEnv]); err != nil {
		return nil, err
	}
	switch tok, api := strings.TrimSuffix(string(out[KeyJobToken]), "\n"), strings.TrimSuffix(string(out[KeyJobAPI]), "\n"); {
	case tok == "":
		return nil, fmt.Errorf("jobpod: the job API token is empty")
	case strings.ContainsAny(tok, "\r\n"):
		return nil, fmt.Errorf("jobpod: the job API token contains a line break")
	case api == "" || strings.ContainsAny(api, "\r\n"):
		return nil, fmt.Errorf("jobpod: the job API URL is empty or contains a line break")
	case len(out[KeyCA]) == 0:
		// The wrapper exits with 80 without the key ca.crt (Spec 5.3.4).
		return nil, fmt.Errorf("jobpod: the internal CA (server.internalCaFile) is empty (ADR-027)")
	}
	if v, ok := out[KeyPresetToken]; ok {
		// Spec 5.5.8: the preset token is a line of the key redact.
		tok := string(v)
		if tok == "" || strings.ContainsAny(tok, "\r\n") || !slices.Contains(strings.Split(string(out[KeyRedact]), "\n"), tok) {
			return nil, fmt.Errorf("jobpod: the preset token is empty, contains a line break or is not a line of redact")
		}
	}
	return &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      JobName(jobID),
			Namespace: Namespace,
			Labels: map[string]string{
				LabelName:   NameValue,
				LabelKind:   KindJob,
				LabelJob:    jobID,
				LabelTenant: tenant,
				LabelPool:   pool,
			},
		},
		Type:      corev1.SecretTypeOpaque,
		Immutable: new(true),
		Data:      out,
	}, nil
}

// CheckSecret is the input of the Secret of a check Pod (Spec 5.16.4).
type CheckSecret struct {
	Pool     string
	Checksum string
	// Config is the check configuration of Spec 5.16.2, with each secret
	// value already replaced by the text "redacted".
	Config []byte
}

// BuildCheckSecret returns the check Secret of Spec 5.16.4: the one key
// config.json, no ca.crt (the check Pod has no network, ADR-027).
func BuildCheckSecret(in CheckSecret) (*corev1.Secret, error) {
	name, err := CheckName(in.Checksum)
	if err != nil {
		return nil, err
	}
	if errs := validation.IsValidLabelValue(in.Pool); len(errs) > 0 || in.Pool == "" {
		return nil, fmt.Errorf("jobpod: label %s value %q is not valid: %v", LabelPool, in.Pool, errs)
	}
	if !json.Valid(in.Config) {
		return nil, fmt.Errorf("jobpod: config.json is not valid JSON")
	}
	return &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: Namespace,
			Labels: map[string]string{
				LabelName: NameValue,
				LabelKind: KindValidate,
				LabelPool: in.Pool,
			},
		},
		Type:      corev1.SecretTypeOpaque,
		Immutable: new(true),
		Data:      map[string][]byte{KeyConfig: withNewline(in.Config)},
	}, nil
}

// OwnerReference is the ownerReference from a Secret to its Pod (Spec
// 5.2.4): Kubernetes then deletes the Secret with the Pod.
func OwnerReference(pod *corev1.Pod) metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: "v1", Kind: "Pod", Name: pod.Name, UID: pod.UID}
}

// OwnerPatch is the JSON merge patch of step 7 of Spec 5.1.5: it sets the
// ownerReference of the Secret to the created Pod. pod must carry the UID
// of the create answer.
func OwnerPatch(pod *corev1.Pod) ([]byte, error) {
	if pod.UID == "" {
		return nil, fmt.Errorf("jobpod: the Pod %s has no UID; the patch needs the create answer (Spec 5.2.6)", pod.Name)
	}
	patch := map[string]any{"metadata": map[string]any{
		"ownerReferences": []metav1.OwnerReference{OwnerReference(pod)},
	}}
	return json.Marshal(patch)
}

// checkEnv checks the text of the env key: each line is NAME=VALUE with a
// name that the wrapper accepts, and no name repeats (Spec 5.3.3).
func checkEnv(env []byte) error {
	text := string(env)
	if text == "" {
		return fmt.Errorf("jobpod: the env key is empty")
	}
	if !strings.HasSuffix(text, "\n") || strings.Contains(text, "\r") {
		return fmt.Errorf("jobpod: the env key must be lines that end with a line feed (Spec 5.2.5)")
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		name, _, ok := strings.Cut(line, "=")
		if !ok {
			return fmt.Errorf("jobpod: an env line has no '='")
		}
		if !config.IsWrapperEnvName(name) {
			return fmt.Errorf("jobpod: env name %q is not on the wrapper allowlist (Spec 5.3.3)", name)
		}
		if seen[name] {
			return fmt.Errorf("jobpod: env name %q is repeated", name)
		}
		seen[name] = true
	}
	return nil
}

func withNewline(b []byte) []byte {
	out := append([]byte(nil), b...)
	if len(out) == 0 || out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	return out
}
