package restapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/apikey"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// The API key operations of M3 (Spec 7.4 "API keys", Spec 8.3). Each needs
// system (the route table authorizes it). Create and revoke write one audit
// row each (Spec 8.3 "Audit catalogue"); the list writes none.

// APIKey is the object ApiKey of Spec 7.4. It never has the secret and
// never has the hash.
type APIKey struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Scopes     []string `json:"scopes"`
	CreatedBy  string   `json:"createdBy"`
	CreatedAt  Time     `json:"createdAt"`
	ExpiresAt  Time     `json:"expiresAt"`
	LastUsedAt *Time    `json:"lastUsedAt"`
	RevokedAt  *Time    `json:"revokedAt"`
}

// APIKeyCreated is the 201 body of the create (Spec 7.4): the ApiKey fields
// and secret, the full key plb_<id>_<secret>. Only this response has it.
type APIKeyCreated struct {
	APIKey
	Secret string `json:"secret"`
}

func apiKeyOf(r apikey.Record) APIKey {
	scopes := r.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	return APIKey{ID: r.ID, Name: r.Name, Scopes: scopes, CreatedBy: r.CreatedBy, CreatedAt: Time(r.CreatedAt),
		ExpiresAt: Time(r.ExpiresAt), LastUsedAt: timePtr(r.LastUsedAt), RevokedAt: timePtr(r.RevokedAt)}
}

// errNoKeyStore is the answer of the key operations without Options.Keys:
// 500 internal, a wiring error (M3 plan Section 2.6).
var errNoKeyStore = errors.New("restapi: the API key operations need Options.Keys")

// apiKeyIDRe is the CHECK of api_key.id (migration 0001, Spec 3.2).
var apiKeyIDRe = regexp.MustCompile(`^[a-z0-9]{8,32}$`)

// apiKeyTarget is the audit target api-key:<id> of Spec 8.3 for the id of a
// request path: the id if an api_key row can have it, else "" (NULL).
//
// Design choice: as the targets queue:<name> and org:<org> of Spec 8.3, an
// id that no row can have gives the target NULL, so that no request text of
// any length reaches the audit table.
func apiKeyTarget(id string) string {
	if !apiKeyIDRe.MatchString(id) {
		return ""
	}
	return "api-key:" + id
}

// listAPIKeys is GET /plumbline/v1/api-keys (Spec 7.4): 200 with every key,
// the newest createdAt first, without a cursor. A read writes no audit row
// (Spec 8.3).
func (h *Handler) listAPIKeys(c *call) error {
	out, err := h.apiKeys(c)
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// apiKeys is the core of listApiKeys and of the API keys screen of the UI
// (M4 Q-1).
func (h *Handler) apiKeys(c *call) ([]APIKey, error) {
	if h.keys == nil {
		return nil, errNoKeyStore
	}
	recs, err := h.keys.List(c.ctx())
	if err != nil {
		return nil, err
	}
	out := make([]APIKey, 0, len(recs))
	for _, r := range recs {
		out = append(out, apiKeyOf(r))
	}
	return out, nil
}

// createKeyBody is the request ApiKeyCreateRequest of Spec 7.4. The schema
// refuses other fields (additionalProperties false). Each field is read
// raw, so that null is refused as a value of the wrong type.
type createKeyBody struct {
	Name      json.RawMessage `json:"name"`
	Scopes    json.RawMessage `json:"scopes"`
	ExpiresIn json.RawMessage `json:"expiresIn"`
}

// newKey is a create request after the checks of Spec 7.4.
type newKey struct {
	name     string
	scopes   []string // without duplicates, in the order of the first occurrences
	grants   []auth.Grant
	system   bool
	lifetime time.Duration
}

func invalidBody(format string, args ...any) error {
	return apierr.New(apierr.CodeInvalidBody, fmt.Sprintf(format, args...))
}

// isNull reports a raw value that is absent or JSON null.
func isNull(v json.RawMessage) bool {
	return len(v) == 0 || bytes.Equal(bytes.TrimSpace(v), []byte("null"))
}

// parseCreateKey applies the create checks of Spec 7.4 to the body; each
// failed check gets 400 invalid-body:
//
//   - the body is a JSON object with the keys name and scopes and the
//     optional key expiresIn, and no other key;
//   - without expiresIn, the lifetime is api.keys.defaultLifetime; a value
//     above api.keys.maxLifetime, or a value that is not a positive
//     duration, is refused; each positive duration up to the maximum is
//     valid (M3 critic addition C-4: no lower bound);
//   - name has 1 to 100 Unicode code points, without a control character;
//   - each scope matches the grammar of Spec 8.3; a duplicate scope goes,
//     the order of the first occurrences stays.
//
// Design choice: expiresIn has the form of Go durations (time.ParseDuration,
// for example 2160h or 90m), the example form of Spec 7.4.
func parseCreateKey(body []byte, keys config.APIKeys) (newKey, error) {
	var b createKeyBody
	if err := apierr.DecodeStrictBytes(body, &b); err != nil {
		return newKey{}, err
	}
	var k newKey
	k.lifetime = keys.DefaultLifetime
	if len(b.ExpiresIn) > 0 {
		var s string
		if isNull(b.ExpiresIn) || json.Unmarshal(b.ExpiresIn, &s) != nil {
			return newKey{}, invalidBody("expiresIn must be a duration string, for example 2160h")
		}
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return newKey{}, invalidBody("expiresIn must be a positive duration, for example 2160h")
		}
		k.lifetime = d
	}
	if k.lifetime > keys.MaxLifetime {
		return newKey{}, invalidBody("expiresIn must be at most api.keys.maxLifetime (%s)", keys.MaxLifetime)
	}
	if isNull(b.Name) || json.Unmarshal(b.Name, &k.name) != nil {
		return newKey{}, invalidBody("name must be a string")
	}
	if err := apikey.CheckName(k.name); err != nil {
		return newKey{}, invalidBody("name: %v", err)
	}
	var scopes []string
	if isNull(b.Scopes) || json.Unmarshal(b.Scopes, &scopes) != nil {
		return newKey{}, invalidBody("scopes must be an array of scope strings")
	}
	grants, system, err := apikey.ParseScopes(scopes)
	if err != nil {
		return newKey{}, invalidBody("scopes: %v", err)
	}
	k.scopes, k.grants, k.system = apikey.Dedupe(scopes), grants, system
	return k, nil
}

// createAPIKey is POST /plumbline/v1/api-keys (Spec 7.4, Spec 8.3): it
// checks the body (parseCreateKey), then the held scopes: a scope that the
// caller does not hold gets 403 and the audit row denied (Spec 8.3 "Held
// scopes", apikey.Covers). The key and its audit row api-key.create
// (target api-key:<id>, details name, scopes and expiresAt) commit in one
// transaction. 201 has the ApiKey fields and secret; the secret is never
// logged and never stored (only its SHA-256, Spec 8.3).
//
// Design choice: the details of a denied or failed row are the catalogue
// keys that the checks of the body gave (Spec 8.3): none after a 400, name,
// scopes and expiresAt after a 403. Such a row has the target NULL,
// because no key ID exists yet.
func (h *Handler) createAPIKey(c *call) error {
	// The body checks need no store, so a body above the limit gets 400
	// body-too-large also without Options.Keys (Spec 7.1).
	body, err := readBody(c.r)
	if err != nil {
		return err
	}
	out, err := h.createKey(c, body)
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusCreated, out)
	return nil
}

// createKey runs createApiKey for the request body: the core of the REST
// operation and of the key create of the UI (M4 Q-1). The result holds the
// secret; the caller shows it one time.
func (h *Handler) createKey(c *call, body []byte) (*APIKeyCreated, error) {
	k, err := parseCreateKey(body, h.cfg.API.Keys)
	if err != nil {
		return nil, err
	}
	if h.keys == nil {
		return nil, errNoKeyStore
	}
	expiresAt := h.now().Add(k.lifetime)
	c.details = map[string]any{"name": k.name, "scopes": k.scopes, "expiresAt": FormatTime(expiresAt)}
	if !apikey.Covers(c.p, k.grants, k.system) {
		return nil, errForbidden{}
	}
	ctx := c.ctx()
	var rec apikey.Record
	var key apikey.Key
	err = h.inTx(ctx, func(tx pgx.Tx) error {
		var err error
		if rec, key, err = h.keys.Create(ctx, tx, k.name, k.scopes, expiresAt, c.p.Subject); err != nil {
			return err
		}
		c.target = apiKeyTarget(rec.ID)
		return h.audit(ctx, tx, c, auditOK, c.details)
	})
	if err != nil {
		c.target = "" // the key was not stored
		return nil, err
	}
	return &APIKeyCreated{APIKey: apiKeyOf(rec), Secret: key.Full}, nil
}

// revokeAPIKey is DELETE /plumbline/v1/api-keys/{id} (Spec 7.4, Spec 8.3):
// 204, also for a key that is revoked already; an id without a row gets 404
// api-key-not-found. The revoke and its audit row api-key.revoke (target
// api-key:<id>, no details) commit in one transaction; the revoke of a
// revoked key also writes the ok row (Spec 8.3).
func (h *Handler) revokeAPIKey(c *call) error {
	id, err := url.PathUnescape(c.params[0])
	if err != nil {
		return errAPIKeyNotFound()
	}
	if _, err := h.revokeKey(c, id); err != nil {
		return err
	}
	c.w.WriteHeader(http.StatusNoContent)
	return nil
}

// revokeKey runs revokeApiKey for the decoded id and returns the revoked
// key: the core of the REST operation and of the key revoke of the UI (M4
// Q-1).
func (h *Handler) revokeKey(c *call, id string) (*APIKey, error) {
	c.target = apiKeyTarget(id)
	if h.keys == nil {
		return nil, errNoKeyStore
	}
	if c.target == "" {
		return nil, errAPIKeyNotFound()
	}
	ctx := c.ctx()
	var rec apikey.Record
	err := h.inTx(ctx, func(tx pgx.Tx) error {
		var err error
		if rec, _, err = h.keys.Revoke(ctx, tx, id); err != nil {
			return err
		}
		return h.audit(ctx, tx, c, auditOK, nil)
	})
	if errors.Is(err, apikey.ErrNotFound) {
		return nil, errAPIKeyNotFound()
	}
	if err != nil {
		return nil, err
	}
	k := apiKeyOf(rec)
	return &k, nil
}

func errAPIKeyNotFound() *apierr.Error {
	return apierr.New(apierr.CodeAPIKeyNotFound, "no API key has this id")
}
