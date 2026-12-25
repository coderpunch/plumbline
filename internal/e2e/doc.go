// Package e2e holds the in-process end-to-end tests of the M1 run path
// (Spec 13.2, Spec 13.4.3) and the assemblies of IT-13 and IT-14 of M2
// (Spec 13.4.4): the depot tests add a real depot-kv (the pinned Valkey
// image, internal/depot/kvtest) and two in-process depot-http replicas.
// The M5 tests (Spec 13.4.7) add IT-19 (packages_test.go), IT-20
// (events_test.go), the fleet part of IT-21 (events_sinks_test.go, with the
// pinned Kafka image of internal/events/kafkatest), IT-24
// (remediate_test.go, with the OSV fixture of internal/remediate/osvtest),
// IT-25 (mergeconfidence_test.go, with the fake Mend server of
// internal/testfake/mend), ST-18 (st18_test.go), the M5 part of IT-10
// (secrets_m5_test.go) and the in-process ST-06 case of the Packages run
// (ui_packages_test.go).
// The tests run the roles of the one binary (internal/roles) against a scratch PostgreSQL database, the fake GitHub
// API of internal/testfake/github and the client-go fake clientset. A small
// kubelet simulator in the tests moves the job Pods through their phases,
// serves the container log, and plays the job API calls of the wrapper of
// Spec 5.3 over TLS with the job API token of the job Secret.
//
// The package has no code outside its tests. The tests skip without the
// build tag integration, or without PLUMBLINE_TEST_DATABASE_URL or
// TEST_DATABASE_URL (internal/dbtest, Spec 13.1.5).
package e2e
