// Package kind holds the real-cluster tests of Spec 13.2 that run on kind:
// KT-01 (job lifecycle with the stub job image), KT-02 (caps, start rate,
// spread, maxPending and the quota on three Kata nodes), KT-03 (the wrapper
// with the fake CLI), KT-04 (live stdout capture), KT-07 (controller
// failover), ST-07 (admission policy) and SP-16 (a declared assignment
// before App Sync). The tests have the build tag kind and need the cluster of
// setup.sh; README.md gives the steps.
package kind
