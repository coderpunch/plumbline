package logstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
)

// maxDownload is the largest live heap of one open download (Spec 3.5.5).
const maxDownload = 4 << 20

// noise returns n random bytes: zstd stores them as they are.
func noise(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.NewChaCha8([32]byte{byte(n)}).Read(b)
	return b
}

// text returns n random letters: zstd compresses them to the half.
func text(n int) []byte {
	b := noise(n)
	for i := range b {
		b[i] = 'a' + b[i]%16
	}
	return b
}

// readMemory reads the log of open. held is what the reader holds after the
// first byte, while its client does not read; peak is the largest live heap
// of the full read.
func readMemory(t *testing.T, open func() io.ReadCloser) (held, peak int64, sum [32]byte) {
	t.Helper()
	h := sha256.New()
	base := logstoretest.LiveHeap()
	rc := open()
	if _, err := io.CopyN(h, rc, 1); err != nil {
		t.Fatal(err)
	}
	held = logstoretest.LiveHeap() - base
	peak = held + logstoretest.PeakHeap(func() {
		if _, err := io.Copy(h, rc); err != nil {
			t.Error(err)
		}
	})
	if err := rc.Close(); err != nil {
		t.Error(err)
	}
	return held, peak, [32]byte(h.Sum(nil))
}

func mib(n int64) string { return fmt.Sprintf("%.2f MiB", float64(n)/(1<<20)) }

// TestDownloadMemory checks Spec 3.5.5 and Spec 7.3.4: an open download of a
// log holds at most 4 MiB, for the most hostile content and also while its
// client does not read. The debug log is a stream of parts, and the stdout
// is a list of chunks with one line of 1 MiB each.
func TestDownloadMemory(t *testing.T) {
	if !logstoretest.ExactHeap(t) {
		return
	}
	env := logstoretest.New(t)
	ctx := context.Background()
	stores, err := NewStores(config.LogStore{}, env.API)
	if err != nil {
		t.Fatal(err)
	}
	reader := NewReader(env.API, stores, 30)

	debug := env.ActiveJob(t, "coderpunch/mem-debug")
	body := append(noise(10<<20), text(10<<20)...)
	if _, err := NewArtifacts(stores, 30, nil).Put(ctx, env.API, PutRequest{JobID: debug.ID, Attempt: 1, RepoID: debug.RepoID,
		Kind: KindDebugLog, LogKey: debug.LogKey, Body: bytes.NewReader(body), Max: 128 << 20}); err != nil {
		t.Fatal(err)
	}

	stdout := env.ActiveJob(t, "coderpunch/mem-stdout")
	w, err := NewChunkWriter(ChunkWriterConfig{JobID: stdout.ID, Attempt: 1})
	if err != nil {
		t.Fatal(err)
	}
	var lines bytes.Buffer
	for i := range 20 {
		line := noise(DefaultLineBytes - i)
		w.WriteLine(time.Now(), line)
		lines.Write(append(line, '\n'))
		c, _ := w.Flush()
		storeChunk(t, env, c)
	}

	for _, c := range []struct {
		name, source string
		job          logstoretest.Job
		want         []byte
	}{
		{"debug log", SourceDebugLog, debug, body},
		{"stdout", SourceStdout, stdout, lines.Bytes()},
	} {
		t.Run(c.name, func(t *testing.T) {
			held, peak, sum := readMemory(t, func() io.ReadCloser {
				jl, err := reader.Open(ctx, c.job.ID)
				if err != nil {
					t.Fatal(err)
				}
				if jl.Source != c.source {
					t.Fatalf("source %s", jl.Source)
				}
				return jl.Body
			})
			t.Logf("held %s, peak %s", mib(held), mib(peak))
			if sum != sha256.Sum256(c.want) {
				t.Error("the download is not the stored log")
			}
			if held > maxDownload || peak > maxDownload {
				t.Errorf("a download holds %s for a client that does not read, and at most %s", mib(held), mib(peak))
			}
		})
	}
}

// TestOpenChunksParts checks Spec 3.5.5: the reader of the stdout reads a
// large chunk in parts and goes on with the next chunk, also when the
// length of a chunk is a multiple of the part size.
func TestOpenChunksParts(t *testing.T) {
	env := logstoretest.New(t)
	job := env.ActiveJob(t, "coderpunch/parts")
	enc, err := NewZstdWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	// noise does not compress: the frame has some bytes more than its text.
	frame := func(size int) (text, frame []byte) {
		for n := size; n > 0; n-- {
			text = noise(n)
			if frame = enc.EncodeAll(text, nil); len(frame) == size {
				return text, frame
			}
		}
		t.Fatalf("no frame has %d bytes", size)
		return nil, nil
	}
	var want []byte
	for seq, size := range []int{100, PartSize, PartSize + 1, 2 * PartSize, 100, 3*PartSize - 1} {
		text, data := frame(size)
		want = append(want, text...)
		env.Exec(t, `INSERT INTO plumbline.job_log_chunk (job_id, attempt, seq, data, raw_bytes, line_count, first_time, last_time)
VALUES ($1, 1, $2, $3, $4, 1, now(), now()), ($1, 2, $2, $3, $4, 1, now(), now())`, job.ID, 3*seq, data, len(text))
	}
	rc, err := OpenChunks(context.Background(), env.API, job.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, rc); !bytes.Equal(got, want) {
		t.Errorf("%d bytes, want the %d bytes of attempt 1", len(got), len(want))
	}
}

// storedHeader is the header of the zstd frame of an artifact.
func storedHeader(t *testing.T, env *logstoretest.Env, id int64) zstd.Header {
	t.Helper()
	var part []byte
	if err := env.Admin.QueryRow(context.Background(),
		`SELECT data FROM plumbline.job_artifact_part WHERE artifact_id = $1 AND part_no = 0`, id).Scan(&part); err != nil {
		t.Fatal(err)
	}
	var h zstd.Header
	if err := h.Decode(part); err != nil {
		t.Fatal(err)
	}
	return h
}

// TestStoredWindow checks Spec 3.5.4: a stored debug log and a stored report
// have a zstd window of 1 MiB, so a reader needs no more.
func TestStoredWindow(t *testing.T) {
	env := logstoretest.New(t)
	stores, err := NewStores(config.LogStore{}, env.API)
	if err != nil {
		t.Fatal(err)
	}
	job := env.ActiveJob(t, "coderpunch/window")
	for _, kind := range []string{KindDebugLog, KindReport} {
		st, err := NewArtifacts(stores, 30, nil).Put(context.Background(), env.API, PutRequest{JobID: job.ID, Attempt: 1,
			RepoID: job.RepoID, Kind: kind, LogKey: job.LogKey, Body: bytes.NewReader(noise(3 << 20)), Max: 16 << 20})
		if err != nil {
			t.Fatal(err)
		}
		if h := storedHeader(t, env, st.ArtifactID); h.WindowSize != 1<<20 {
			t.Errorf("%s: window of %d bytes, want 1 MiB", kind, h.WindowSize)
		}
	}
}
