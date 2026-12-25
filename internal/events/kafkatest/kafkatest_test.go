package kafkatest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

// Spec 13.1.2 (M5 Q-4): a Go test keeps the pin of .github/workflows/ci.yml
// equal to the pin of the test helper, and the pin is a digest.
func TestImageMatchesCI(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^  PLUMBLINE_TEST_KAFKA_IMAGE: (\S+)$`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("ci.yml has no PLUMBLINE_TEST_KAFKA_IMAGE line")
	}
	if string(m[1]) != Image {
		t.Errorf("ci.yml pins %s, kafkatest pins %s", m[1], Image)
	}
	if !regexp.MustCompile(`^docker\.io/apache/kafka:[0-9.]+@sha256:[0-9a-f]{64}$`).MatchString(Image) {
		t.Errorf("Image %s is not a digest pin of apache/kafka", Image)
	}
	if !regexp.MustCompile(`(?m)^ +run: docker pull -q "\$PLUMBLINE_TEST_KAFKA_IMAGE"$`).Match(raw) {
		t.Error("the go job of ci.yml does not pull the Kafka test image")
	}
}

// Spec 13.1.2 and Spec 13.1.5 (the Docker rule of the Valkey and S3
// tests): without the tag the test skips; with the tag and without Docker
// a local run skips and a CI run fails.
func TestLevel(t *testing.T) {
	noDocker := func() error { return errors.New("no daemon") }
	okDocker := func() error { return nil }
	env := func(ci string) func(string) string {
		return func(k string) string {
			if k == "CI" {
				return ci
			}
			return ""
		}
	}
	skip, fail := level(env("1"), noDocker)
	if !integration {
		if skip == "" || fail != "" {
			t.Errorf("without the tag: skip %q, fail %q", skip, fail)
		}
		return
	}
	if fail == "" {
		t.Error("CI without Docker does not fail")
	}
	if skip, fail = level(env(""), noDocker); skip == "" || fail != "" {
		t.Errorf("local run without Docker: skip %q, fail %q", skip, fail)
	}
	if skip, fail = level(env("1"), okDocker); skip != "" || fail != "" {
		t.Errorf("with Docker: skip %q, fail %q", skip, fail)
	}
}

// Start gives a broker without topics; a created topic takes a record that
// Consume reads back.
func TestStart(t *testing.T) {
	b := Start(t)
	if b.TopicExists(t, "plumbline-events") {
		t.Fatal("a new broker has the topic")
	}
	b.CreateTopic(t, "plumbline-events")
	if !b.TopicExists(t, "plumbline-events") {
		t.Fatal("the topic was not created")
	}
	cl, err := kgo.NewClient(kgo.SeedBrokers(b.Addr), kgo.DefaultProduceTopic("plumbline-events"))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := cl.ProduceSync(ctx, &kgo.Record{Key: []byte("k"), Value: []byte("v")}).FirstErr(); err != nil {
		t.Fatal(err)
	}
	recs := b.Consume(t, "plumbline-events", 1, 30*time.Second)
	if len(recs) != 1 || string(recs[0].Value) != "v" {
		t.Fatalf("records %v", recs)
	}
}
