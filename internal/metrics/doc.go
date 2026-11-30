// Package metrics holds the Prometheus metrics of Plumbline: the catalogue
// of Spec 10.4 as prometheus/client_golang collectors.
//
// Each role makes its collectors on its own registry, which it serves at
// GET /metrics on port 9090 (Spec 10.4.1):
//
//   - all roles: NewCommon (Spec 10.4.2), with the Go and process collectors;
//   - plumbline-webhook: NewWebhook (Spec 10.4.3);
//   - plumbline-api: NewAPI (Spec 10.4.4);
//   - plumbline-controller: NewController (Spec 10.4.5), exported only while
//     the replica holds the lease controller (TakeLease, LoseLease), except
//     plumbline_token_operations_total, which each replica exports (D-13);
//   - depot-http: NewDepotHTTP (Spec 10.4.6).
//
// Each counter whose label values are a fixed set exists with the value 0
// from the start of the role and from each lease take (Spec 10.4.1, Spec
// 10.5.2). The constructors and TakeLease do this with ZeroInit; the sets
// that the code or the YAML file gives are arguments.
//
// The recording rules and the alerts of Spec 10.4.8, Spec 10.4.9 and Spec
// 10.5 are chart YAML, not part of this package.
package metrics
