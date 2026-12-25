//go:build !integration

package kafkatest

// integration: this build is the test level go, without a Kafka broker
// (Spec 13.1.2, Spec 13.1.5).
const integration = false
