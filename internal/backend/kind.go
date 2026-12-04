package backend

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Kind is what a tab runs: claude, a terminal, or a web page (browser). A
// tab's kind is set when it is made and never changes.
type Kind string

const (
	KindClaude   Kind = "claude"
	KindTerminal Kind = "terminal"
	KindBrowser  Kind = "browser"
)

func (k Kind) valid() error {
	if k != KindClaude && k != KindTerminal && k != KindBrowser {
		return fmt.Errorf("unknown tab kind %q", k)
	}
	return nil
}

// agent reports whether the kind runs an agent, which has hooks, a
// conversation to continue and a startup message.
func (k Kind) agent() bool { return k == KindClaude }

// process reports whether the kind runs a process in a pty. A browser tab
// is a page the window shows; its backend only connects it (Dial).
func (k Kind) process() bool { return k != KindBrowser }

// Options are what a tab starts with, as New tab and Tab settings send
// them. Each kind takes its own: claude a directory, startup message and
// arguments; a terminal a directory and a command (Shell, "" for the login
// shell); a browser tab its address.
type Options struct {
	Cwd           string
	Args          []string
	Resume        ResumeMode
	ResumeMessage string
	Shell         string
	URL           string
}

// normalize keeps what the kind takes and checks it: a directory that
// exists ("~" for home, "" for def), an address with a scheme (http:// when
// none is typed).
func (o Options) normalize(k Kind, def string) (Options, error) {
	switch k {
	case KindBrowser:
		u, err := pageURL(o.URL)
		return Options{URL: u}, err
	case KindTerminal:
		o = Options{Cwd: o.Cwd, Shell: strings.TrimSpace(o.Shell), Resume: ResumeOff}
	}
	if err := o.Resume.valid(); err != nil {
		return o, err
	}
	o.ResumeMessage = strings.TrimSpace(o.ResumeMessage)
	if o.Cwd = expandHome(strings.TrimSpace(o.Cwd)); o.Cwd == "" {
		o.Cwd = def
	}
	if st, err := os.Stat(o.Cwd); err != nil || !st.IsDir() {
		return o, fmt.Errorf("%q is not a directory", o.Cwd)
	}
	return o, nil
}

// pageURL is a browser tab's address: http or https, http:// when typed
// without a scheme (localhost:3000).
func pageURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("type an address")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%q isn't a web address", raw)
	}
	return u.String(), nil
}

// defaultName is a new tab's name when New tab gives none: its folder, or
// its page's host.
func defaultName(k Kind, o Options) string {
	if k == KindBrowser {
		if u, err := url.Parse(o.URL); err == nil {
			return u.Host
		}
	}
	return filepath.Base(o.Cwd)
}
