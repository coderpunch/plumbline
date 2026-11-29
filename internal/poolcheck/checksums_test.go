package poolcheck

import (
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/leader"
)

var _ dispatch.Checksums = (*Checksums)(nil)

// TestChecksums (Spec 5.16.2): the checksums of the runner are those of the
// builder, one for each pool of the YAML file; a pool whose checksum cannot
// be computed has none, so its gate config-check stays closed.
func TestChecksums(t *testing.T) {
	cfg, b := loadConfig(t, baseYAML, baseFiles())
	r, err := New(Options{Config: cfg, Builder: b, Platform: checkPlatform(), Client: fake.NewClientset(),
		Fencer: leader.PoolFencer{}, Images: images(nil), Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	for _, pool := range []string{"default", "canary"} {
		want, err := b.PoolChecksum(pool, checkPlatform())
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := r.Checksums().Checksum(pool); !ok || got != want {
			t.Errorf("Checksum(%s) = %s, %v; want %s", pool, got, ok, want)
		}
	}
	if _, ok := r.Checksums().Checksum("other"); ok {
		t.Error("a checksum for a pool that is not in the YAML file")
	}
	if _, ok := (*Checksums)(nil).Checksum("default"); ok {
		t.Error("a nil Checksums has a checksum")
	}

	// The tenant file cannot be read when the checksum is computed.
	files := baseFiles()
	cfg2, b2 := loadConfig(t, baseYAML, files)
	delete(files, hostRulesFn)
	r2, err := New(Options{Config: cfg2, Builder: b2, Platform: checkPlatform(), Client: fake.NewClientset(),
		Fencer: leader.PoolFencer{}, Images: images(nil), Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r2.Checksums().Checksum("default"); ok {
		t.Error("a checksum without the tenant file")
	}
}

// TestNewRequiresOptions: New refuses missing inputs.
func TestNewRequiresOptions(t *testing.T) {
	cfg, b := loadConfig(t, baseYAML, baseFiles())
	full := Options{Config: cfg, Builder: b, Client: fake.NewClientset(), Fencer: leader.PoolFencer{}, Images: images(nil)}
	tests := []struct {
		name string
		edit func(*Options)
	}{
		{"no config", func(o *Options) { o.Config = nil }},
		{"no builder", func(o *Options) { o.Builder = nil }},
		{"no client", func(o *Options) { o.Client = nil }},
		{"no fencer", func(o *Options) { o.Fencer = nil }},
		{"no images", func(o *Options) { o.Images = nil }},
	}
	for _, tt := range tests {
		o := full
		tt.edit(&o)
		if _, err := New(o); err == nil {
			t.Errorf("%s: New passed", tt.name)
		}
	}
}
