package poolcheck

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/dispatch"
)

// stateRow is one pool_state row.
type stateRow struct {
	sum, image, imageState string
	version                *string
}

func (v *env) states(t *testing.T) map[string]stateRow {
	t.Helper()
	rows, err := v.pool.Query(context.Background(),
		`SELECT pool, config_checksum, image, renovate_version, image_state FROM plumbline.pool_state`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]stateRow{}
	for rows.Next() {
		var pool string
		var s stateRow
		if err := rows.Scan(&pool, &s.sum, &s.image, &s.version, &s.imageState); err != nil {
			t.Fatal(err)
		}
		out[pool] = s
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// resultImages is an image check with results (dispatch.ImageResults).
type resultImages struct {
	mu  sync.Mutex
	res map[string]dispatch.ImageResult
}

func (i *resultImages) Supported(pool string) bool {
	r, ok := i.ImageResult(pool)
	return ok && r.State == dispatch.ImageUsable
}

func (i *resultImages) ImageResult(pool string) (dispatch.ImageResult, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	r, ok := i.res[pool]
	return r, ok
}

func (i *resultImages) set(pool string, r dispatch.ImageResult) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.res[pool] = r
}

// TestPoolStateChecksums is Spec 5.16.3 and Spec 3.2.14 (M3 plan W6a): at
// the start, the leader writes the current checksum and the configured
// image of each pool into pool_state, in its fenced transaction, and
// deletes the row of a pool that the configuration does not have. The image
// result stays while the image is the same; a new image gets pending and
// no version.
func TestPoolStateChecksums(t *testing.T) {
	v := newEnv(t)
	r := v.runner(t, baseYAML, testTimings(), nil)
	defSum, _ := sumOf(t, r, "default")
	canSum, _ := sumOf(t, r, "canary")
	v.db.Exec(`INSERT INTO plumbline.pool_state (pool, config_checksum, image, renovate_version, image_state) VALUES
  ('default', 'old', $1, '45.3.2', 'usable'),
  ('canary', 'old', 'ghcr.io/coderpunch/plumbline-job:45.2.0@sha256:feed', '45.2.0', 'image-refused'),
  ('removed', 'old', $1, '45.3.2', 'usable')`, testImage)

	run(t, r, v.fence)
	waitFor(t, "pool_state rows of the start", func() bool {
		s := v.states(t)
		_, removed := s["removed"]
		return !removed && s["default"].sum == defSum && s["canary"].sum == canSum
	})
	s := v.states(t)
	if d := s["default"]; d.image != testImage || d.imageState != "usable" || str(d.version) != "45.3.2" {
		t.Errorf("default = %+v %v; the image result of the same image stays", d, str(d.version))
	}
	if c := s["canary"]; c.image != testImage || c.imageState != "pending" || c.version != nil {
		t.Errorf("canary = %+v %v; a new image gets pending and no version", c, str(c.version))
	}
	if len(s) != 2 {
		t.Errorf("pool_state has %d rows, want 2", len(s))
	}
}

// TestPoolStateNoChecksum is Spec 5.16.3 and Spec 7.4 (M3 critic addition
// C-13): a pool of the configuration whose checksum could not be computed
// gets the checksum "", so the API answers configCheck pending.
func TestPoolStateNoChecksum(t *testing.T) {
	v := newEnv(t)
	cfg, _ := loadConfig(t, baseYAML, baseFiles())
	ctx := context.Background()
	sum := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	err := pgx.BeginFunc(ctx, v.pool, func(tx pgx.Tx) error {
		return writePoolState(ctx, tx, cfg, []poolInput{{name: "default", image: testImage, sum: sum}})
	})
	if err != nil {
		t.Fatal(err)
	}
	s := v.states(t)
	if s["default"].sum != sum || s["canary"].sum != "" || s["canary"].imageState != "pending" {
		t.Fatalf("rows = %+v", s)
	}
}

// TestPoolStateImageResults is Spec 5.3.2 step 6 and Spec 3.2.14: the
// leader writes the result of the image check of each pool (image,
// renovate_version and image_state) into its pool_state row in a fenced
// transaction, and again when the result changes.
func TestPoolStateImageResults(t *testing.T) {
	v := newEnv(t)
	cfg, b := loadConfig(t, baseYAML, baseFiles())
	imgs := &resultImages{res: map[string]dispatch.ImageResult{
		"default": {Image: testImage, RenovateVersion: "45.3.2", State: dispatch.ImageUsable},
		"canary":  {State: dispatch.ImageRefused},
	}}
	r, err := New(Options{Config: cfg, Builder: b, Platform: checkPlatform(), Client: v.client, Fencer: v.fencer,
		Images: imgs, Log: quiet(), Timings: testTimings()})
	if err != nil {
		t.Fatal(err)
	}
	defSum, _ := sumOf(t, r, "default")
	run(t, r, v.fence)
	waitFor(t, "the image results in pool_state", func() bool {
		s := v.states(t)
		d, c := s["default"], s["canary"]
		return d.sum == defSum && d.imageState == "usable" && str(d.version) == "45.3.2" &&
			c.imageState == "image-refused" && c.version == nil && c.image == testImage
	})
	imgs.set("default", dispatch.ImageResult{Image: testImage, RenovateVersion: "45.3.2", State: dispatch.ImageRefused})
	waitFor(t, "the changed result in pool_state", func() bool {
		return v.states(t)["default"].imageState == "image-refused"
	})
}
