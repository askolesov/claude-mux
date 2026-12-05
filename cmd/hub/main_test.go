package main

import (
	"crypto/rand"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/askolesov/claude-mux/internal/hub"
	"github.com/askolesov/claude-mux/internal/lockfile"
)

func TestStartedByOS(t *testing.T) {
	for _, c := range []struct {
		name string
		term string
		ppid int
		want bool
	}{
		{"Finder or Explorer", "", 1, true},
		{"open in a terminal", "xterm-256color", 1, true},
		{"a terminal", "xterm-256color", 4242, false},
	} {
		if got := startedByOS(c.term, c.ppid); got != c.want {
			t.Errorf("%s: startedByOS = %v, want %v", c.name, got, c.want)
		}
	}
}

// A second start finds the running hub in its lock file, address and key,
// and opens its page with the key; with another key the hub doesn't answer.
func TestSecondStart(t *testing.T) {
	h, err := hub.New(t.TempDir(), hub.Backends{}, hub.Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key := rand.Text()
	srv := httptest.NewServer(h.Handler(key, nil))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	path := filepath.Join(t.TempDir(), "hub.lock")
	lock, err := lockfile.Acquire(path, fmt.Sprintf("%d %s %s", os.Getpid(), addr, key))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()

	_, err = lockfile.Acquire(path, "4242 127.0.0.1:1 other")
	holder, held := lockfile.IsHeld(err)
	if !held {
		t.Fatalf("not held: %v", err)
	}
	pid, other, otherKey := parseHolder(holder)
	if pid != strconv.Itoa(os.Getpid()) || other != addr || otherKey != key {
		t.Fatalf("parsed %q %q %q from %q", pid, other, otherKey, holder)
	}
	if !answers("http://"+other, otherKey) {
		t.Error("the running hub doesn't answer its own key")
	}
	if answers("http://"+other, "") || answers("http://"+other, rand.Text()) {
		t.Error("the running hub answers without its key")
	}
	if got := pageURL("http://"+other, otherKey); got != "http://"+addr+"/#key="+key {
		t.Errorf("page address %q", got)
	}
	// A hub older than the key wrote only its pid and address.
	if _, a, k := parseHolder("4242 127.0.0.1:7777"); a != "127.0.0.1:7777" || k != "" || pageURL("http://"+a, k) != "http://127.0.0.1:7777" {
		t.Errorf("an older hub's lock: %q %q", a, k)
	}
}
