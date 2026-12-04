package hub

import (
	_ "embed"
	"encoding/json"
)

// What's new: after an update, the first window on the new version shows
// its highlights once (docs/redesign, WhatsNew.dc.html). The notes ship
// inside the build, in whatsnew.json, newest first, so they show offline;
// a release adds its entry under its tag.

//go:embed whatsnew.json
var whatsNewJSON []byte

// Notes are a version's highlights for What's new.
type Notes struct {
	Version    string      `json:"version"`
	Highlights []Highlight `json:"highlights"`
	More       string      `json:"more,omitempty"` // one line for the rest
}

// Highlight is one of them: an icon (browser, term, claude, bolt), a line
// and a sentence.
type Highlight struct {
	Icon  string `json:"icon"`
	Title string `json:"title"`
	Text  string `json:"text"`
}

// notesFor is what's new in version; a development build shows the newest.
func notesFor(version string) *Notes {
	var all []Notes
	if json.Unmarshal(whatsNewJSON, &all) != nil || len(all) == 0 {
		return nil
	}
	if _, ok := semver(version); !ok {
		return &all[0]
	}
	for i := range all {
		if all[i].Version == version {
			return &all[i]
		}
	}
	return nil
}

// SeenWhatsNew notes that a window showed What's new for this version.
func (u *updater) SeenWhatsNew() {
	u.st.change(func(h *hubState) {
		if h.Update.Updated != nil {
			h.Update.Updated.Seen = true
		}
	})
	u.onChange()
}
