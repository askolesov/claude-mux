package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/askolesov/claude-mux/internal/backend"
	"github.com/askolesov/claude-mux/internal/migrate"
)

// hubState is hub.json, everything the hub keeps: its settings, the
// environments in sidebar order (local among them), and what the update
// check last found. It is at version len(hubSteps(…)), migrations.go.
type hubState struct {
	Version      int         `json:"version"`
	Settings     Settings    `json:"settings"`
	Environments []EnvConfig `json:"environments"`
	Update       updateState `json:"update"`
	// ResumeDefault is the message every tab got when it started again,
	// before v0.7 gave each tab its own. Kept for backends that haven't
	// upgraded their backend.json yet (backend/migrations.go); the global
	// message in Settings is a new setting, not this one.
	ResumeDefault backend.StartupMessage `json:"resumeDefault,omitzero"`
}

// Settings are the hub's settings, set in the page.
type Settings struct {
	CheckUpdates bool    `json:"checkUpdates"`
	EveryDays    int     `json:"everyDays"`
	Channel      Channel `json:"channel,omitempty"` // stable (also "") or rc (channels.go)
	// StartupMessage is the global message: every tab gets it, before its
	// own, when its claude starts again. Off unless set.
	StartupMessage backend.StartupMessage `json:"startupMessage"`
	Page           json.RawMessage        `json:"page,omitempty"` // the page's own settings, which the hub keeps without reading
}

// maxStartupMessage caps the global message: it travels in the backend's
// and claude's command lines.
const maxStartupMessage = 4000

func (s Settings) validate() error {
	if s.Channel != "" && s.Channel != ChannelStable && s.Channel != ChannelRC {
		return fmt.Errorf("no update channel %q", s.Channel)
	}
	if s.EveryDays < 1 || s.EveryDays > 365 {
		return errors.New("check every 1 to 365 days")
	}
	if len(s.StartupMessage.Message) > maxStartupMessage {
		return fmt.Errorf("the startup message is over %d characters", maxStartupMessage)
	}
	return nil
}

type updateState struct {
	LastCheck time.Time `json:"lastCheck,omitzero"`
	// Installed is when each version was installed by an update or by
	// going back (keep.go), for Settings › Updates.
	Installed map[string]time.Time `json:"installed,omitempty"`
	// Updated is the last update installed, for What's new: shown once,
	// the first time a window opens on the new version (whatsnew.go).
	Updated *updated `json:"updated,omitempty"`
}

type updated struct {
	From string    `json:"from"`
	To   string    `json:"to"`
	At   time.Time `json:"at"`
	Seen bool      `json:"seen,omitempty"`
}

// store keeps hub.json, written whole on every change.
type store struct {
	path string

	mu sync.Mutex
	s  hubState
}

func openStore(dir string) (*store, error) {
	st := &store{path: filepath.Join(dir, "hub.json")}
	st.s.Settings = Settings{CheckUpdates: true, EveryDays: 1}
	steps := hubSteps(dir)
	data, upgraded, err := migrate.Load(st.path, steps)
	if err == nil && data == nil {
		// A first start, or one from before v0.4 with only environments.json,
		// which step 1 reads.
		data, upgraded, err = migrate.Upgrade([]byte("{}"), steps)
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &st.s); err != nil {
		return nil, fmt.Errorf("%s: %w", st.path, err)
	}
	st.s.Version = len(steps)
	if !slices.ContainsFunc(st.s.Environments, func(e EnvConfig) bool { return e.Kind == KindLocal }) {
		st.s.Environments = append([]EnvConfig{{Name: "local", Kind: KindLocal}}, st.s.Environments...)
	}
	if upgraded {
		st.change(func(*hubState) {})
		_ = os.Rename(filepath.Join(dir, "environments.json"), filepath.Join(dir, "environments.json.bak"))
	}
	return st, nil
}

// get is a copy of what hub.json holds.
func (st *store) get() hubState {
	st.mu.Lock()
	defer st.mu.Unlock()
	s := st.s
	s.Environments = slices.Clone(s.Environments)
	return s
}

// change applies f and writes hub.json. A write that fails is logged: the
// change holds in memory, and the next one writes it again.
func (st *store) change(f func(*hubState)) {
	st.mu.Lock()
	defer st.mu.Unlock()
	f(&st.s)
	if err := migrate.Save(st.path, st.s); err != nil {
		fmt.Fprintln(os.Stderr, "claude-mux: saving hub.json:", err)
	}
}
