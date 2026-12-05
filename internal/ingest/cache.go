package ingest

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/jackc/pgx/v5"
	"github.com/klauspost/compress/zstd"
)

// CachePayloadMaxBytes is the limit of the decoded JSON of the repository
// cache payload: 256 MiB (initial, Spec 7.6 step 1).
const CachePayloadMaxBytes = 256 << 20

// cacheEnvelopeMaxBytes bounds the zstd decode of a stored copy: the
// envelope holds the payload as Base64 of the Brotli data, so it is never
// larger than the decoded JSON in practice.
//
// Design choice: the bound of the envelope is the payload limit; the job API
// already refuses an upload above limits.uploads.cacheMaxBytes (Spec 7.5).
const cacheEnvelopeMaxBytes = CachePayloadMaxBytes

// cacheSQL reads the copy that this job uploaded, else the newest stored
// generation (Spec 7.6 "Inputs": the wrapper does not upload an unchanged
// file, Spec 6.2).
const cacheSQL = `
SELECT data FROM plumbline.repo_cache
 WHERE repo_id = $1
 ORDER BY (job_id = $2) DESC, generation DESC
 LIMIT 1`

// loadCache runs step 1 of Spec 7.6 for the repository cache: zstd of the
// stored copy, the CLI envelope (its repository must be the job
// repository), Base64, then Brotli with the limit of 256 MiB
// (renovate/lib/util/compress.ts:L8-L32), then the strict decoder of step 2.
// Each failure of the input is a warning, not a task error: the ingest then
// continues without the cache (nil). A database error is returned.
func (g *Ingester) loadCache(ctx context.Context, in Input, log *slog.Logger) (*Cache, error) {
	var stored []byte
	err := g.o.DB.QueryRow(ctx, cacheSQL, in.RepoID, in.JobID).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the repository cache: %w", err)
	}
	c, err := DecodeCache(stored, in.FullName)
	if err != nil {
		log.Warn("ingest: the repository cache is not used", "error", err.Error())
		return nil, nil
	}
	return c, nil
}

// cacheEnvelope is the local repository cache file of the CLI
// (renovate/lib/util/cache/repository/impl/base.ts:L80-L101).
type cacheEnvelope struct {
	Repository *string `json:"repository"`
	Payload    *string `json:"payload"`
}

// DecodeCache decodes a stored repository cache copy (zstd of the CLI
// envelope) of the repository fullName into the values that the ingest reads.
func DecodeCache(stored []byte, fullName string) (*Cache, error) {
	dec, err := zstd.NewReader(bytes.NewReader(stored), zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxMemory(cacheEnvelopeMaxBytes))
	if err != nil {
		return nil, err
	}
	envelope, err := io.ReadAll(io.LimitReader(dec, cacheEnvelopeMaxBytes+1))
	// Close the decoder before the decode of the envelope: it holds the
	// stored copy and its own buffers (Spec 7.6 step 2: the decode holds at
	// most 2 copies of the size of the envelope at one time).
	dec.Close()
	if err != nil {
		return nil, fmt.Errorf("the stored copy does not decode: %w", err)
	}
	if len(envelope) > cacheEnvelopeMaxBytes {
		return nil, errors.New("the envelope is above the limit")
	}
	return DecodeEnvelope(envelope, fullName)
}

// DecodeEnvelope decodes the CLI envelope of the repository fullName into
// the values that the ingest reads (Spec 7.6 step 1 and step 2). The payload
// goes as a stream through Base64, Brotli and the strict decoder, so the
// decode never holds the decoded JSON (up to 256 MiB) in memory.
func DecodeEnvelope(envelope []byte, fullName string) (*Cache, error) {
	var env cacheEnvelope
	if err := json.Unmarshal(envelope, &env); err != nil {
		return nil, fmt.Errorf("the envelope is not a JSON object: %w", err)
	}
	if env.Repository == nil || !strings.EqualFold(*env.Repository, fullName) {
		return nil, errors.New("the repository of the cache is not the job repository")
	}
	if env.Payload == nil || *env.Payload == "" {
		return nil, errors.New("the envelope has no payload")
	}
	b64 := &errReader{r: base64.NewDecoder(base64.StdEncoding, strings.NewReader(*env.Payload))}
	br := &errReader{r: brotli.NewReader(b64)}
	c, err := decodeCachePayload(br, CachePayloadMaxBytes)
	switch {
	case errors.Is(err, errCacheTooLarge):
		return nil, err
	case b64.err != nil:
		return nil, errors.New("the payload is not Base64")
	case br.err != nil:
		return nil, errors.New("the payload is not Brotli data")
	case err != nil:
		return nil, fmt.Errorf("the payload does not decode: %w", err)
	}
	return c, nil
}
