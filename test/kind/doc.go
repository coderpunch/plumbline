// Package kind holds the real-cluster tests of Spec 13.2 that run on kind:
// KT-01 (job lifecycle with the stub job image), KT-03 (the wrapper with the
// fake CLI), KT-04 (live stdout capture), KT-07 (controller failover) and
// ST-07 (admission policy). The tests have the build tag kind and need the
// cluster of setup.sh; README.md gives the steps.
package kind
