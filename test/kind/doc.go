// Package kind holds the real-cluster tests of Spec 13.2 that run on kind:
// KT-01 (job lifecycle with the stub job image), KT-02 (caps, start rate,
// spread, maxPending and the quota on three Kata nodes), KT-03 (the wrapper
// with the fake CLI), KT-04 (live stdout capture), KT-07 (controller
// failover), ST-07 (admission policy), SP-16 (a declared assignment before
// App Sync) and, from M2, KT-06 (the depot gates and a depot-kv restart),
// the Valkey password of ST-16, the in-repo part of SP-17 (the pool key
// dryRun) and the job series join of KT-01, and from M4 KT-05 (the browser
// tests of the Web UI, browser/kt05.mjs) and the test of record of ST-06
// (the UI session, st06_test.go and browser/st06.mjs). The tests have the build tag kind and need the cluster of
// setup.sh; README.md gives the steps.
package kind
