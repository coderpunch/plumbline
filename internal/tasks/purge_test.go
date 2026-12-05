package tasks

import (
	"bytes"
	"encoding/json"
	"testing"
)

// m2PurgePayload is the purge payload of the release before M3 (commit
// 0edae87 and M1 at 1497884): only requestedBy.
type m2PurgePayload struct {
	RequestedBy string `json:"requestedBy,omitempty"`
}

// TestPurgePayloadReadableByPreviousRelease: Spec 3.7.5 step 4 and Spec
// 10.7.1 step 4 run plumbline-api replicas of release N and N-1 together, and
// Spec 10.7.2 lets the owner set the image of N-1 again. Both claim the purge
// task of the same task table (executor api), so the payload that this
// release stores must decode under the strict decode of the release before
// (DisallowUnknownFields), for each caller kind of Spec 8.3.
func TestPurgePayloadReadableByPreviousRelease(t *testing.T) {
	for _, actor := range []string{"server-secret", "api-key:0123456789abcdef", "github:101", ""} {
		raw := Purge(actor).Payload
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		var old m2PurgePayload
		if err := d.Decode(&old); err != nil {
			t.Errorf("%q: payload %s does not decode with the M2 shape: %v", actor, raw, err)
			continue
		}
		if old.RequestedBy != actor {
			t.Errorf("%q: M2 reads requestedBy %q", actor, old.RequestedBy)
		}
	}
}

// TestPurgeActor: Spec 8.3 jobs.purge has the actor and the actor_kind of
// the request. The actor_kind follows from the actor form of the Spec 8.3
// caller table (Design choice: the payload keeps only requestedBy, see
// TestPurgePayloadReadableByPreviousRelease). An actorKind in the payload
// (written by a later release) wins; a payload without a requester is the
// actor system:purge with the kind system (Spec 3.2).
func TestPurgeActor(t *testing.T) {
	cases := []struct {
		name      string
		p         PurgePayload
		actor     string
		actorKind string
	}{
		{"server secret", PurgePayload{RequestedBy: "server-secret"}, "server-secret", "server-secret"},
		{"api key", PurgePayload{RequestedBy: "api-key:0123456789abcdef"}, "api-key:0123456789abcdef", "api-key"},
		{"platform token", PurgePayload{RequestedBy: "github:101"}, "github:101", "github"},
		{"role", PurgePayload{RequestedBy: "system:config"}, "system:config", "system"},
		{"no requester", PurgePayload{}, PurgeActor, "system"},
		{"kind of a later release", PurgePayload{RequestedBy: "oidc:https://id.example#u1", ActorKind: "gateway"},
			"oidc:https://id.example#u1", "gateway"},
	}
	for _, c := range cases {
		actor, kind := purgeActor(c.p)
		if actor != c.actor || kind != c.actorKind {
			t.Errorf("%s: purgeActor = %q, %q; want %q, %q", c.name, actor, kind, c.actor, c.actorKind)
		}
	}
}
