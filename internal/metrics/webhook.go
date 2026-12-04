package metrics

import "github.com/prometheus/client_golang/prometheus"

// Webhook holds the metrics of plumbline-webhook (Spec 10.4.3).
type Webhook struct {
	Deliveries *prometheus.CounterVec // platform, event, result
}

// NewWebhook registers the metrics of plumbline-webhook on reg. It makes the
// series of plumbline_webhook_deliveries_total with 0 for each platform,
// event and result (Spec 10.4.1). platforms and events are the fixed sets of
// the code: the configured platform types and the event names that the
// handler labels.
func NewWebhook(reg prometheus.Registerer, platforms, events []string) (*Webhook, error) {
	b := newBuilder(webhookDefs)
	m := &Webhook{Deliveries: b.counterVec("plumbline_webhook_deliveries_total")}
	if err := b.register(reg); err != nil {
		return nil, err
	}
	ZeroInit(m.Deliveries, platforms, events, webhookResults)
	return m, nil
}
