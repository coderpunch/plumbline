//go:build !integration

package dbtest

// integration: this build is the test level go, without a database
// (Spec 13.1.2, Spec 13.1.5).
const integration = false
