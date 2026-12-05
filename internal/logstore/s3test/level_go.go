//go:build !integration

package s3test

// integration: this build is the test level go, without a local S3 store
// (Spec 13.1.2, Spec 13.1.5).
const integration = false
