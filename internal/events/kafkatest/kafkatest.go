// Package kafkatest starts a throwaway Kafka broker for the tests of the
// kafka sink (IT-20, IT-21): the Apache-2.0 image apache/kafka, pinned by
// its multi-arch index digest, as a single KRaft node in Docker (Spec
// 13.1.2; Design choice: M5 Q-4).
//
// The tests that use it are tests of the level pg (Spec 13.2: IT-21 has the
// Env pg): they run only with the build tag integration (Spec 13.1.5);
// without the tag they skip. Without Docker, local runs skip the test and
// CI runs (CI set) fail, as for the depot-kv and S3 tests.
// PLUMBLINE_TEST_KAFKA_IMAGE replaces the image (Spec 9.3).
//
// The broker never gets a topic by itself: Plumbline does not create
// topics (Spec 7.9), so a test creates its topic with CreateTopic, which
// runs kafka-topics.sh in the container. The broker keeps its default
// auto.create.topics.enable=true, so a client that asked for a topic
// creation would get one: TopicExists then shows that the sink never asks.
package kafkatest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

// Image is the pinned Kafka image of the tests (Spec 13.1.2): the
// multi-arch index digest of apache/kafka:4.4.0 (checked with docker buildx
// imagetools inspect on 2026-12-25). The go job of .github/workflows/ci.yml
// pulls the same pin (TestImageMatchesCI).
const Image = "docker.io/apache/kafka:4.4.0@sha256:833b867a9585a141da455dc2b57431c65cbccb27f11c91f694444cca9f777e0f"

// EnvImage replaces Image (Spec 9.3, Spec 13.1.2).
const EnvImage = "PLUMBLINE_TEST_KAFKA_IMAGE"

// internalListener is the listener of the tools inside the container.
const internalListener = "localhost:29092"

// Broker is one throwaway broker.
type Broker struct {
	// Addr is 127.0.0.1:<port>, the bootstrap address for the host.
	Addr      string
	container string
}

// level is the decision of Start: skip or fail without the tag or Docker.
func level(getenv func(string) string, docker func() error) (skip, fail string) {
	if !integration {
		return "Kafka test of the level pg; run it with go test -tags integration (Spec 13.1.5)", ""
	}
	if err := docker(); err != nil {
		if getenv("CI") != "" {
			return "", "Docker is not available; the Kafka tests must run in CI: " + err.Error()
		}
		return "Docker is not available; skipping the Kafka integration test", ""
	}
	return "", ""
}

func dockerInfo() error {
	out, err := exec.Command("docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker info: %v: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

// Start starts a broker and stops it when the test ends.
func Start(t testing.TB) *Broker {
	t.Helper()
	skip, fail := level(os.Getenv, dockerInfo)
	if fail != "" {
		t.Fatal(fail)
	}
	if skip != "" {
		t.Skip(skip)
	}
	image := os.Getenv(EnvImage)
	if image == "" {
		image = Image
	}
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	var suffix [4]byte
	_, _ = rand.Read(suffix[:])
	b := &Broker{
		Addr:      net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
		container: fmt.Sprintf("plumbline-kafkatest-%d-%s", os.Getpid(), hex.EncodeToString(suffix[:])),
	}
	env := []string{
		"KAFKA_NODE_ID=1",
		"KAFKA_PROCESS_ROLES=broker,controller",
		"KAFKA_LISTENERS=PLAINTEXT://:9092,INTERNAL://:29092,CONTROLLER://:9093",
		"KAFKA_ADVERTISED_LISTENERS=PLAINTEXT://" + b.Addr + ",INTERNAL://" + internalListener,
		"KAFKA_LISTENER_SECURITY_PROTOCOL_MAP=PLAINTEXT:PLAINTEXT,INTERNAL:PLAINTEXT,CONTROLLER:PLAINTEXT",
		"KAFKA_INTER_BROKER_LISTENER_NAME=INTERNAL",
		"KAFKA_CONTROLLER_LISTENER_NAMES=CONTROLLER",
		"KAFKA_CONTROLLER_QUORUM_VOTERS=1@localhost:9093",
		"KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR=1",
		"KAFKA_TRANSACTION_STATE_LOG_REPLICATION_FACTOR=1",
		"KAFKA_TRANSACTION_STATE_LOG_MIN_ISR=1",
		"KAFKA_GROUP_INITIAL_REBALANCE_DELAY_MS=0",
		"KAFKA_NUM_PARTITIONS=1",
	}
	args := []string{"run", "-d", "--name", b.container, "-p", b.Addr + ":9092"}
	for _, e := range env {
		args = append(args, "-e", e)
	}
	args = append(args, image)
	if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
		t.Fatalf("starting %s: %v: %s", image, err, bytes.TrimSpace(out))
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", b.container).Run() })
	b.waitReady(t)
	return b
}

// waitReady waits until the broker answers a metadata request on the host
// listener and the tools answer on the internal listener.
func (b *Broker) waitReady(t testing.TB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cl, err := kgo.NewClient(kgo.SeedBrokers(b.Addr))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	for {
		pctx, pcancel := context.WithTimeout(ctx, 2*time.Second)
		err := cl.Ping(pctx)
		pcancel()
		if err == nil {
			if _, terr := b.topics(); terr == nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			out, _ := exec.Command("docker", "logs", "--tail", "50", b.container).CombinedOutput()
			t.Fatalf("the Kafka broker did not start: %v\n%s", err, out)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (b *Broker) tool(args ...string) ([]byte, error) {
	full := append([]string{"exec", b.container, "/opt/kafka/bin/kafka-topics.sh", "--bootstrap-server", internalListener}, args...)
	return exec.Command("docker", full...).CombinedOutput()
}

func (b *Broker) topics() ([]string, error) {
	out, err := b.tool("--list")
	if err != nil {
		return nil, fmt.Errorf("%v: %s", err, bytes.TrimSpace(out))
	}
	return strings.Fields(string(out)), nil
}

// CreateTopic creates a topic with one partition and the topic
// configuration entries configs ("key=value", e.g. "max.message.bytes=4000").
func (b *Broker) CreateTopic(t testing.TB, name string, configs ...string) {
	t.Helper()
	args := []string{"--create", "--topic", name, "--partitions", "1", "--replication-factor", "1"}
	for _, c := range configs {
		args = append(args, "--config", c)
	}
	if out, err := b.tool(args...); err != nil {
		t.Fatalf("creating the topic %s: %v: %s", name, err, bytes.TrimSpace(out))
	}
}

// TopicExists reports whether the broker has the topic.
func (b *Broker) TopicExists(t testing.TB, name string) bool {
	t.Helper()
	list, err := b.topics()
	if err != nil {
		t.Fatalf("listing the topics: %v", err)
	}
	return slices.Contains(list, name)
}

// Stop stops the broker container; Resume starts it again with the same
// address and data (IT-21: a broker fault does not stop the publisher).
func (b *Broker) Stop(t testing.TB) {
	t.Helper()
	if out, err := exec.Command("docker", "stop", "-t", "5", b.container).CombinedOutput(); err != nil {
		t.Fatalf("stopping the broker: %v: %s", err, bytes.TrimSpace(out))
	}
}

// Resume starts the stopped broker and waits until it answers.
func (b *Broker) Resume(t testing.TB) {
	t.Helper()
	if out, err := exec.Command("docker", "start", b.container).CombinedOutput(); err != nil {
		t.Fatalf("starting the broker: %v: %s", err, bytes.TrimSpace(out))
	}
	b.waitReady(t)
}

// Pause freezes the broker container (docker pause): its connections stay
// open, but it answers no request, as a hung broker does (IT-21: a call
// keeps its deadline). The cleanup unpauses it.
func (b *Broker) Pause(t testing.TB) {
	t.Helper()
	if out, err := exec.Command("docker", "pause", b.container).CombinedOutput(); err != nil {
		t.Fatalf("pausing the broker: %v: %s", err, bytes.TrimSpace(out))
	}
	t.Cleanup(func() { _ = exec.Command("docker", "unpause", b.container).Run() })
}

// Consume reads the records of topic from the start until it has n records
// or the timeout passes, and returns them.
func (b *Broker) Consume(t testing.TB, topic string, n int, timeout time.Duration) []*kgo.Record {
	t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(b.Addr), kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var out []*kgo.Record
	for len(out) < n {
		fs := cl.PollFetches(ctx)
		if ctx.Err() != nil {
			break
		}
		for _, e := range fs.Errors() {
			t.Logf("fetch error %s/%d: %v", e.Topic, e.Partition, e.Err)
		}
		out = append(out, fs.Records()...)
	}
	return out
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port, nil
}
