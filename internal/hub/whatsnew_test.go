package hub

import (
	"testing"
	"time"
)

func TestWhatsNewNotes(t *testing.T) {
	newest := notesFor("dev")
	if newest == nil || len(newest.Highlights) == 0 || len(newest.Highlights) > 3 {
		t.Fatalf("newest notes: %+v", newest)
	}
	if n := notesFor(newest.Version); n == nil || n.Version != newest.Version {
		t.Errorf("by version: %+v", n)
	}
	if notesFor("v0.0.1") != nil {
		t.Error("notes for a version without any")
	}
}

func TestWhatsNewOnceAfterAnUpdate(t *testing.T) {
	dir := t.TempDir()
	st, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ver := notesFor("dev").Version
	u := newUpdater(st, dir, ver, func() {})
	if u.View().ShowWhatsNew {
		t.Error("shown on a fresh install")
	}
	st.change(func(h *hubState) { h.Update.Updated = &updated{From: "v0.7.15", To: ver, At: time.Now()} })
	if v := u.View(); !v.ShowWhatsNew || v.UpdatedFrom != "v0.7.15" {
		t.Errorf("after the update: %+v", v)
	}
	u.SeenWhatsNew()
	if u.View().ShowWhatsNew {
		t.Error("shown again")
	}
}
