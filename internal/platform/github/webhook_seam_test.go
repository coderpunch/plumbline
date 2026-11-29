package github

import (
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/webhook"
)

// TestVerifyErrorsArePlatformErrors: the GitHub errors wrap the
// platform-neutral ones, so the intake, which knows only the platform
// contract, answers 401 and 400 (Spec 4.5.1 steps 2 and 3).
func TestVerifyErrorsArePlatformErrors(t *testing.T) {
	if !errors.Is(ErrBadSignature, platform.ErrBadSignature) || errors.Is(ErrBadSignature, platform.ErrMissingHeader) {
		t.Errorf("ErrBadSignature does not match only platform.ErrBadSignature")
	}
	if !errors.Is(ErrMissingHeader, platform.ErrMissingHeader) || errors.Is(ErrMissingHeader, platform.ErrBadSignature) {
		t.Errorf("ErrMissingHeader does not match only platform.ErrMissingHeader")
	}
	if ErrBadSignature.Error() != "github: bad or absent X-Hub-Signature-256" {
		t.Errorf("text %q", ErrBadSignature.Error())
	}
	v, err := NewVerifier([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	var p platform.DeliveryPeeker = v
	h := http.Header{}
	h.Set(HeaderEvent, "push")
	h.Set(HeaderDelivery, "d-1")
	if d := p.Peek(h); d.Event != "push" || d.ID != "d-1" {
		t.Errorf("Peek = %+v", d)
	}
}

// TestWebhookMetricEvents: the fixed event label set of the intake
// (Spec 10.4.1, Spec 10.4.3) holds each event of the GitHub map of
// Spec 4.5.4. The intake lists the names itself, because it does not import
// this package.
func TestWebhookMetricEvents(t *testing.T) {
	events := []string{EventPing, EventInstallation, EventInstallationRepositories, EventRepository,
		EventPush, EventPullRequest, EventIssues, "issue_comment", EventCheckSuite, EventCheckRun,
		EventStatus, EventSecurityAdvisory}
	for _, e := range events {
		if !slices.Contains(webhook.MetricEvents, e) {
			t.Errorf("webhook.MetricEvents lacks %q", e)
		}
	}
	if len(webhook.MetricEvents) != len(events)+1 || !slices.Contains(webhook.MetricEvents, webhook.EventOther) {
		t.Errorf("webhook.MetricEvents = %v, want the map events and %q", webhook.MetricEvents, webhook.EventOther)
	}
}
