package hub

import (
	"strings"
	"testing"
)

var someReleases = []release{
	{Tag: "v0.9.4-rc.2", Prerelease: true},
	{Tag: "v0.9.3"},
	{Tag: "v0.9.4-rc.1", Prerelease: true},
	{Tag: "v0.9.2"},
	{Tag: "v0.9.5", Draft: true},
	{Tag: "nightly", Prerelease: true},
}

func versions(list []ReleaseView) string {
	var out []string
	for _, r := range list {
		v := r.Version
		if r.Latest {
			v += " latest"
		}
		if r.Installed {
			v += " installed"
		}
		if r.Older {
			v += " older"
		}
		out = append(out, v)
	}
	return strings.Join(out, ", ")
}

func TestChannelReleases(t *testing.T) {
	if got := versions(channelReleases(someReleases, ChannelStable, "v0.9.2")); got != "v0.9.3 latest, v0.9.2 installed" {
		t.Errorf("stable: %s", got)
	}
	if got := versions(channelReleases(someReleases, ChannelRC, "v0.9.2")); got != "v0.9.4-rc.2 latest, v0.9.4-rc.1, v0.9.3, v0.9.2 installed" {
		t.Errorf("rc: %s", got)
	}
	// On an RC, switched to Stable: the RC still shows, as installed.
	if got := versions(channelReleases(someReleases, ChannelStable, "v0.9.4-rc.1")); got != "v0.9.4-rc.1 installed, v0.9.3 latest older, v0.9.2 older" {
		t.Errorf("stable on an rc: %s", got)
	}
	// A stable after the last RC is the newest on the RC channel too.
	withStable := append([]release{{Tag: "v0.9.4"}}, someReleases...)
	if got := channelReleases(withStable, ChannelRC, "v0.9.4-rc.2"); got[0].Version != "v0.9.4" {
		t.Errorf("rc after a stable: %s", versions(got))
	}
}
