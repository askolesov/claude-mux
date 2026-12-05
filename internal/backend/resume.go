package backend

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// StartupMessage is a first prompt a tab gets whenever its claude starts
// again (claude-mux restarted, Restart, Resume), and whether it is on; the
// text is kept while it is off, to turn it back on. There are two: the
// page's Settings set the global one, which every tab gets, and the hub
// gives a backend at launch (-global, Flag) and on every change (PUT
// /api/global-message); and each tab may have its own (Tab settings), which
// comes after the global one.
type StartupMessage struct {
	Enabled bool   `json:"enabled"`
	Message string `json:"message"`
}

// MaxStartupMessage caps a startup message, in characters: it travels in the
// backend's and claude's command lines. The page's text boxes have the same
// maxlength, which counts no fewer than this does.
const MaxStartupMessage = 4000

// Validate checks the message's length, the one rule for the global
// message and a tab's own.
func (m StartupMessage) Validate() error {
	if utf8.RuneCountInString(m.Message) > MaxStartupMessage {
		return fmt.Errorf("the startup message is over %d characters", MaxStartupMessage)
	}
	return nil
}

// Flag is the message as a backend argument: base64url, so that it passes
// through any shell unquoted.
func (m StartupMessage) Flag() string {
	data, _ := json.Marshal(m)
	return base64.RawURLEncoding.EncodeToString(data)
}

// ParseStartupFlag reads what Flag wrote.
func ParseStartupFlag(s string) (StartupMessage, error) {
	var m StartupMessage
	data, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(data, &m)
	}
	return m, err
}

// text is the message when it is on, trimmed; "" when off.
func (m StartupMessage) text() string {
	if !m.Enabled {
		return ""
	}
	return strings.TrimSpace(m.Message)
}

// startupPrompt is what a tab gets as its first prompt when its claude
// starts again: the global message, then the tab's own, a blank line
// between; "" for neither.
func startupPrompt(global, own StartupMessage) string {
	switch g, tab := global.text(), own.text(); {
	case g == "":
		return tab
	case tab == "":
		return g
	default:
		return g + "\n\n" + tab
	}
}
