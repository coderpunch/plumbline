package github

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// HookDelivery is one item of GET /app/hook/deliveries (Spec 4.2.6).
// GUID is the X-GitHub-Delivery value (webhook_inbox.delivery_id). ID is a
// different, numeric value: the redelivery call takes it (R-12).
type HookDelivery struct {
	ID             int64     `json:"id"`
	GUID           string    `json:"guid"`
	DeliveredAt    time.Time `json:"delivered_at"`
	Redelivery     bool      `json:"redelivery"`
	Status         string    `json:"status"` // "OK" for a delivery that GitHub counts as done
	StatusCode     int       `json:"status_code"`
	Event          string    `json:"event"`
	Action         string    `json:"action"`
	InstallationID int64     `json:"installation_id"`
	RepositoryID   int64     `json:"repository_id"`
}

// DeliveryStatusOK is the status of a delivery that completed its GUID
// (Spec 4.2.6 step 3).
const DeliveryStatusOK = "OK"

// Redeliverer holds the delivery calls of App Sync on GitHub (Spec 4.2.6).
// The *Client of NewDiscoverer implements it.
//
// Design choice: platform.Discoverer has no delivery methods (Spec 4.1.1);
// the failed-delivery steps exist only on GitHub, so App Sync reaches them
// through this GitHub interface.
type Redeliverer interface {
	// ListDeliveries reads GET /app/hook/deliveries with per_page=100 and the
	// cursor of the Link header, newest first. It calls visit for each page;
	// visit returns false to stop (Spec 4.2.6 step 1).
	ListDeliveries(ctx context.Context, visit func([]HookDelivery) (bool, error)) error
	// Redeliver calls POST /app/hook/deliveries/{id}/attempts with the numeric
	// id of a delivery (Spec 4.2.6 step 4).
	Redeliver(ctx context.Context, id int64) error
}

var _ Redeliverer = (*Client)(nil)

// ListDeliveries implements Redeliverer with the App JWT.
func (c *Client) ListDeliveries(ctx context.Context, visit func([]HookDelivery) (bool, error)) error {
	path := fmt.Sprintf("/app/hook/deliveries?per_page=%d", pageSize)
	for path != "" {
		var page []HookDelivery
		resp, err := c.getJSON(ctx, path, c.appAuth, &page)
		if err != nil {
			return err
		}
		more, err := visit(page)
		if err != nil || !more || len(page) == 0 {
			return err
		}
		path = c.nextLink(resp.header)
	}
	return nil
}

// Redeliver implements Redeliverer with the App JWT. GitHub answers 202.
func (c *Client) Redeliver(ctx context.Context, id int64) error {
	path := fmt.Sprintf("/app/hook/deliveries/%d/attempts", id)
	_, err := c.do(ctx, request{method: http.MethodPost, path: path, auth: c.appAuth})
	return err
}
