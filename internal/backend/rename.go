package backend

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// renameWait is how long a Claude tab's new name waits for claude to report
// it back; after that, claude's name wins.
const renameWait = 15 * time.Second

// CheckName is a tab's, a group's or an environment's name as typed:
// trimmed, and an error for one that is empty or more than one line.
func CheckName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, "\r\n") {
		return "", errors.New("a name is one line, not empty")
	}
	return name, nil
}

// MaxNote caps a tab's note, in characters: it shows after the name.
const MaxNote = 200

// SetNote sets the text shown after a tab's name, "" for none. It is the
// tab's own, apart from the name: nothing is typed into the session, and a
// rename keeps it. Whatever writes it (an agent's status, a reminder)
// decides what it means.
func (m *Manager) SetNote(id, note string) error {
	note = strings.TrimSpace(note)
	if strings.IndexFunc(note, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' }) >= 0 {
		return errors.New("a note is one line of text: no control characters or line breaks")
	}
	if n := utf8.RuneCountInString(note); n > MaxNote {
		return fmt.Errorf("a note is at most %d characters, not %d", MaxNote, n)
	}
	s, err := m.Get(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	changed := s.Note != note
	s.Note = note
	s.mu.Unlock()
	if changed {
		m.save()
		m.changes.Notify()
	}
	return nil
}

// Rename names a tab; the new name shows at once. A Claude tab's name is
// claude's too: Rename types /rename into the session, after clearing the
// input line (a half-typed prompt there is lost), once claude is ready for
// a prompt, and WatchNames reads the name back.
func (m *Manager) Rename(id, name string) error {
	name, err := CheckName(name)
	if err != nil {
		return err
	}
	s, err := m.Get(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.Name = name
	if s.Kind == KindClaude || s.runsClaude && s.hooked {
		s.pendingName, s.renamedAt = name, time.Time{}
	}
	s.mu.Unlock()
	m.save()
	m.changes.Notify()
	m.sendRename(s)
	return nil
}

// sendRename types a Claude tab's pending /rename, if claude is ready for a
// prompt and it hasn't been typed yet. Ctrl-U clears the input line first.
func (m *Manager) sendRename(s *Session) {
	s.mu.Lock()
	name := s.pendingName
	due := name != "" && s.renamedAt.IsZero() && s.status == StatusReady && s.proc != nil
	if due {
		s.renamedAt = time.Now()
	}
	s.mu.Unlock()
	if due {
		s.typeLine("\x15/rename " + name)
	}
}
