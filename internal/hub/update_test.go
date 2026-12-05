package hub

import (
	"strings"
	"testing"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"v0.2.1", "v0.2.0", true},
		{"v0.10.0", "v0.9.9", true},
		{"v1.0.0", "v0.99.99", true},
		{"v0.2.0", "v0.2.0", false},
		{"v0.1.9", "v0.2.0", false},
		{"v0.3.0", "dev", false},
		{"v0.3.0-rc.1", "v0.2.0", true},
		{"v0.3.0", "v0.3.0-rc.2", true}, // a stable after its own RCs
		{"v0.3.0-rc.2", "v0.3.0", false},
		{"v0.3.0-rc.10", "v0.3.0-rc.9", true},
		{"v0.3.0-beta.1", "v0.2.0", false}, // not a release we make
	} {
		if got := newer(c.a, c.b); got != c.want {
			t.Errorf("newer(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// The Stable channel doesn't install a release candidate, even one the
// last check listed.
func TestInstallKeepsToTheChannel(t *testing.T) {
	dir := t.TempDir()
	st, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	u := newUpdater(st, dir, "v0.9.2", func() {})
	u.releases = someReleases
	err = u.Install("v0.9.4-rc.2", func(string) {})
	if err == nil || !strings.Contains(err.Error(), "stable channel") {
		t.Errorf("installed an RC on Stable: %v", err)
	}
	if u.View().Updating {
		t.Error("still updating after the refusal")
	}
}
