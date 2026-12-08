//go:build !integration

package kvtest

// integration: this build is the test level go, without a Valkey server
// (Spec 13.1.2, Spec 13.1.5).
const integration = false
