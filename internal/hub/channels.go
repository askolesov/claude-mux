package hub

import (
	"slices"
	"strconv"
	"strings"
)

// Release channels (Settings › Updates): Stable lists stable releases
// only; Release candidate lists every release, RCs and stable ones, newest
// first. Each channel stays at the newest release on it: on the RC channel
// a stable that comes out after the last RC is the newest there too, so
// nobody is left behind on an RC. Release candidates are tagged
// v1.2.3-rc.N and published as GitHub pre-releases (release.yml), which
// releases before channels never offer (they read releases/latest only).

// Channel is a release channel.
type Channel string

const (
	ChannelStable Channel = "stable"
	ChannelRC     Channel = "rc"
)

// relVersion is a release's version: v1.2.3, or v1.2.3-rc.N, a release
// candidate of v1.2.3.
type relVersion struct {
	n  [3]int
	rc int // 0 for a stable release
}

// parseVersion reads "v1.2.3" or "v1.2.3-rc.N"; anything else (a
// development build) isn't a version.
func parseVersion(s string) (relVersion, bool) {
	var v relVersion
	s, ok := strings.CutPrefix(s, "v")
	if !ok {
		return v, false
	}
	base, rc, isRC := strings.Cut(s, "-rc.")
	if isRC {
		n, err := strconv.Atoi(rc)
		if err != nil || n < 1 {
			return v, false
		}
		v.rc = n
	}
	parts := strings.Split(base, ".")
	if len(parts) != 3 {
		return v, false
	}
	for i, p := range parts {
		x, err := strconv.Atoi(p)
		if err != nil || x < 0 {
			return v, false
		}
		v.n[i] = x
	}
	return v, true
}

// compare orders versions: by number, and a stable release after its own
// release candidates.
func (a relVersion) compare(b relVersion) int {
	for i := range a.n {
		if a.n[i] != b.n[i] {
			return a.n[i] - b.n[i]
		}
	}
	switch {
	case a.rc == b.rc:
		return 0
	case a.rc == 0:
		return 1
	case b.rc == 0:
		return -1
	}
	return a.rc - b.rc
}

// newer says whether release a is newer than b.
func newer(a, b string) bool {
	x, ok1 := parseVersion(a)
	y, ok2 := parseVersion(b)
	return ok1 && ok2 && x.compare(y) > 0
}

// isRC says whether a tag is a release candidate's.
func isRC(tag string) bool {
	v, ok := parseVersion(tag)
	return ok && v.rc > 0
}

// ReleaseView is a release in a channel's list.
type ReleaseView struct {
	Version   string `json:"version"`
	RC        bool   `json:"rc,omitempty"`
	Latest    bool   `json:"latest,omitempty"`    // the newest on the channel
	Installed bool   `json:"installed,omitempty"` // the one running
	Older     bool   `json:"older,omitempty"`     // older than the one running: installing it goes back
	URL       string `json:"url,omitempty"`       // its release notes
}

// channelReleases is a channel's list, newest first: the releases GitHub
// listed that the channel takes, and the running version.
func channelReleases(all []release, channel Channel, current string) []ReleaseView {
	var out []ReleaseView
	seen := map[string]bool{}
	for _, r := range all {
		if r.Draft || seen[r.Tag] {
			continue
		}
		if _, ok := parseVersion(r.Tag); !ok {
			continue
		}
		if channel != ChannelRC && (r.Prerelease || isRC(r.Tag)) {
			continue
		}
		seen[r.Tag] = true
		out = append(out, ReleaseView{Version: r.Tag, RC: isRC(r.Tag), URL: r.URL})
	}
	if _, ok := parseVersion(current); ok && !seen[current] {
		out = append(out, ReleaseView{Version: current, RC: isRC(current)})
	}
	slices.SortFunc(out, func(a, b ReleaseView) int {
		x, _ := parseVersion(a.Version)
		y, _ := parseVersion(b.Version)
		return y.compare(x)
	})
	latest := false
	for i := range out {
		// The newest the channel takes; the running RC on Stable isn't one.
		if !latest && seen[out[i].Version] {
			out[i].Latest, latest = true, true
		}
		out[i].Installed = out[i].Version == current
		out[i].Older = newer(current, out[i].Version)
	}
	return out
}
