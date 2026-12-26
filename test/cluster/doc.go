// Package cluster holds the end-to-end tests of Spec 13.2 at the level
// `h3x`: they run on h3xinfra against the deployed Plumbline (Spec 13.1.5).
// The tests have the build tag cluster. They never run in the CI of a pull
// request. Each test reads its targets (the kubectl context, the API base
// URL, the API key and the sandbox repository names) from its environment
// and skips when one is absent. README.md lists the variables, the
// preconditions and the owner procedures of the checks that are not Go
// tests.
//
// Automated (M1): ET-01, ET-04, ET-05, ET-11 (the result check), ST-03,
// ST-08, ST-10, DT-03 and MT-10 (the measurement). Owner procedures (M1):
// ET-02, ET-03, ET-06, the change steps of ET-11 and the
// invalid-configuration step of ET-01.
//
// Automated (M2, Spec 13.4.4): SP-17, T9, T11, D1, D2, SP-09, ET-07, ET-19,
// MT-01, MT-03, MT-08, MT-09, MT-12, MT-13, SP-06 and SP-21. Owner
// procedures (M2): ET-12, ET-15 and MT-02.
//
// Automated (M3, Spec 13.4.5): ET-08, ET-09 and SP-13. Owner procedures
// (M3): the judgment and the CLI-update step of ET-08, and the SP-13 record
// for an organization without an internal repository.
//
// Automated (M4, Spec 13.4.6): ET-10 (et10_parse_test.go has no build tag
// and tests its parsers in each run) and ST-03 with the UI route. Owner
// procedure (M4): the ET-10 fallback in a browser.
//
// Automated (M5, Spec 13.4.7): SP-12, the M5 part of ST-10 (the event
// sinks, H3X_ST10_SINK_TARGETS), ET-13, SP-11, MT-11 and ET-14 (the
// H3X_ET14_* variables). TestRemediateLogParse, TestRemediateJobChecks,
// TestRemediateFixEvidence, TestSP11Contrast, TestMT11RecordTable,
// TestMT11JobSelection, TestET14Helpers and TestJobLogRead (the job log
// reader of all h3x tests) run on fixed data without a cluster; their files
// (et13_parse_test.go, sp11_parse_test.go, mt11_parse_test.go,
// et14_parse_test.go, joblog_parse_test.go) have no build tag, so they run
// in each go test ./.... Owner procedure (M5): the ET-14 window with the
// stub Mend server (Spec 12.6.5).
package cluster
