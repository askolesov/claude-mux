package backend

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

// tabUsage is `claude-mux-backend tab`'s help, and the skill's reference
// (plugin.go).
const tabUsage = `claude-mux-backend tab: the tabs of this environment, from inside one.

  tab list [--json]                       the groups and tabs, * marks this one
  tab new [claude|terminal|browser]       a new tab, next to this one (default claude)
      [--name NAME] [--cwd DIR] [--group GROUP | --top]
      [--args "ARGS"] [--message TEXT]    claude: its arguments, a startup message
      [--shell COMMAND]                   terminal: a command instead of the shell
      [--url URL]                         browser: the address (from this environment)
  tab close TAB                           close a tab (its process ends)
  tab rename TAB NAME                     rename a tab (a Claude tab's via /rename)
  tab send TAB TEXT [--no-enter]          type TEXT into a tab, then Enter
  tab screen TAB [--lines N]              the last N lines a tab printed (default 40)

TAB is an id from tab list, a tab's name when only one tab has it, or
"self". Only tabs of this environment; run it from a claude-mux tab.
`

// Tab runs `claude-mux-backend tab …`: it talks to the backend of the tab
// it runs in, through the address in CLAUDE_MUX_HOOK (cli.go). It returns
// the exit code.
func Tab(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, _ = io.WriteString(stdout, tabUsage)
		return 0
	}
	c, err := tabClientFromEnv()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "claude-mux tab:", err)
		return 2
	}
	if err := c.run(args, stdout); err != nil {
		_, _ = fmt.Fprintln(stderr, "claude-mux tab:", err)
		return 1
	}
	return 0
}

// tabClient reaches the backend's tab commands API.
type tabClient struct {
	base string // http://127.0.0.1:port/cli/<token>
	self string // the tab it runs in
	http *http.Client
}

// tabClientFromEnv reads CLAUDE_MUX_HOOK, http://host/hook/<token>/<tab id>,
// which every tab of claude-mux gets.
func tabClientFromEnv() (*tabClient, error) {
	hook := os.Getenv("CLAUDE_MUX_HOOK")
	if hook == "" {
		return nil, errors.New("not in a claude-mux tab (CLAUDE_MUX_HOOK isn't set)")
	}
	notOurs := fmt.Errorf("CLAUDE_MUX_HOOK isn't a claude-mux address: %q", hook)
	u, err := url.Parse(hook)
	if err != nil {
		return nil, notOurs
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 3 || parts[0] != "hook" {
		return nil, notOurs
	}
	return &tabClient{base: u.Scheme + "://" + u.Host + "/cli/" + parts[1], self: parts[2], http: &http.Client{Timeout: 30 * time.Second}}, nil
}

func (c *tabClient) ref(r string) string {
	if r == "self" || r == "" {
		return c.self
	}
	return r
}

func (c *tabClient) run(args []string, out io.Writer) error {
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "list", "ls":
		fs := flag.NewFlagSet("tab list", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "print JSON")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		var tree TreeView
		if err := c.call(http.MethodGet, "/tabs", nil, &tree); err != nil {
			return err
		}
		if *asJSON {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(tree)
		}
		printTree(out, tree, c.self)
		return nil
	case "new":
		fs := flag.NewFlagSet("tab new", flag.ContinueOnError)
		name := fs.String("name", "", "its name")
		cwd := fs.String("cwd", "", "its directory (default: the environment's)")
		group := fs.String("group", "", "a group, by id or name, to put it at the end of")
		top := fs.Bool("top", false, "at the environment's top level")
		cargs := fs.String("args", "", "claude's arguments")
		message := fs.String("message", "", "claude's startup message")
		shell := fs.String("shell", "", "a terminal's command")
		addr := fs.String("url", "", "a browser tab's address")
		pos, err := parseArgs(fs, rest)
		if err != nil {
			return err
		}
		kind := "claude"
		switch len(pos) {
		case 0:
		case 1:
			kind = pos[0]
		default:
			return errors.New("usage: tab new [claude|terminal|browser] [flags]")
		}
		if *cwd == "" && kind != "browser" {
			*cwd, _ = os.Getwd()
		}
		body := map[string]any{"kind": kind, "name": *name, "cwd": *cwd, "group": *group, "top": *top, "near": c.self,
			"args": *cargs, "message": *message, "shell": *shell, "url": *addr}
		var v SessionView
		if err := c.call(http.MethodPost, "/tabs", body, &v); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "%s\t%s\t%s\n", v.ID, v.Kind, v.Name)
		return nil
	case "close":
		if len(rest) != 1 {
			return errors.New("usage: tab close TAB")
		}
		return c.call(http.MethodDelete, "/tabs/"+url.PathEscape(c.ref(rest[0])), nil, nil)
	case "rename":
		if len(rest) != 2 {
			return errors.New("usage: tab rename TAB NAME")
		}
		return c.call(http.MethodPut, "/tabs/"+url.PathEscape(c.ref(rest[0]))+"/name", map[string]any{"name": rest[1]}, nil)
	case "send":
		fs := flag.NewFlagSet("tab send", flag.ContinueOnError)
		noEnter := fs.Bool("no-enter", false, "type the text without pressing Enter")
		pos, err := parseArgs(fs, rest)
		if err != nil {
			return err
		}
		if len(pos) < 2 {
			return errors.New("usage: tab send TAB TEXT [--no-enter]")
		}
		text := strings.Join(pos[1:], " ")
		return c.call(http.MethodPost, "/tabs/"+url.PathEscape(c.ref(pos[0]))+"/send", map[string]any{"text": text, "enter": !*noEnter}, nil)
	case "screen":
		fs := flag.NewFlagSet("tab screen", flag.ContinueOnError)
		lines := fs.Int("lines", 40, "how many lines")
		pos, err := parseArgs(fs, rest)
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return errors.New("usage: tab screen TAB [--lines N]")
		}
		res, err := c.http.Get(c.base + "/tabs/" + url.PathEscape(c.ref(pos[0])) + fmt.Sprintf("/screen?lines=%d", *lines))
		if err != nil {
			return err
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode != http.StatusOK {
			return answerError(res)
		}
		_, err = io.Copy(out, res.Body)
		return err
	}
	return fmt.Errorf("no command %q; see `tab --help`", cmd)
}

// parseArgs parses fs's flags wherever they are among args, before or
// after the other arguments, and returns those others in order. A flag
// that takes a value takes the argument after it; after "--" everything is
// an argument.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return pos, nil
		}
		if n := len(args) - len(rest); n > 0 && args[n-1] == "--" {
			return append(pos, rest...), nil
		}
		pos, args = append(pos, rest[0]), rest[1:]
	}
}

// call sends a JSON request and reads the JSON answer into v.
func (c *tabClient) call(method, path string, body, v any) error {
	var r io.Reader
	if body != nil {
		data, _ := json.Marshal(body) // maps of strings and bools: can't fail
		r = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, c.base+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("the backend didn't answer: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		return answerError(res)
	}
	if v == nil || res.StatusCode == http.StatusNoContent {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(v)
}

// answerError is the error a backend answered with.
func answerError(res *http.Response) error {
	var e struct {
		Error string `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&e) == nil && e.Error != "" {
		return errors.New(e.Error)
	}
	return errors.New(res.Status)
}

// printTree prints the tree as the sidebar shows it: groups and tabs in
// order, indented, * before the tab it runs in.
func printTree(out io.Writer, tree TreeView, self string) {
	type item struct {
		group *Group
		tab   *SessionView
		order string
	}
	kids := func(parent string) []item {
		var list []item
		for i := range tree.Groups {
			if tree.Groups[i].Parent == parent {
				list = append(list, item{group: &tree.Groups[i], order: tree.Groups[i].Order})
			}
		}
		for i := range tree.Tabs {
			if tree.Tabs[i].Parent == parent {
				list = append(list, item{tab: &tree.Tabs[i], order: tree.Tabs[i].Order})
			}
		}
		slices.SortStableFunc(list, func(a, b item) int { return cmp.Compare(a.order, b.order) })
		return list
	}
	var walk func(parent string, depth int)
	walk = func(parent string, depth int) {
		pad := strings.Repeat("  ", depth)
		for _, it := range kids(parent) {
			if it.group != nil {
				_, _ = fmt.Fprintf(out, "  %s%s/  (group %s)\n", pad, it.group.Name, it.group.ID)
				walk(it.group.ID, depth+1)
				continue
			}
			t := it.tab
			mark := " "
			if t.ID == self {
				mark = "*"
			}
			where := t.Cwd
			if t.Kind == KindBrowser {
				where = t.URL
			}
			kind := string(t.Kind)
			if t.RunsClaude {
				kind += "+claude"
			}
			_, _ = fmt.Fprintf(out, "%s %s%s  %s  %s  %s  %s\n", mark, pad, t.ID, kind, t.Status, t.Name, where)
		}
	}
	walk("", 0)
}
