package backend

import (
	"flag"
	"slices"
	"testing"
)

func TestParseArgs(t *testing.T) {
	for _, c := range []struct {
		args  []string
		lines int
		enter bool
		pos   []string
	}{
		{[]string{"builder"}, 40, false, []string{"builder"}},
		{[]string{"--lines", "20", "builder"}, 20, false, []string{"builder"}},
		{[]string{"builder", "--lines", "20"}, 20, false, []string{"builder"}},
		{[]string{"--lines=5", "builder", "fix", "it", "--no-enter"}, 5, true, []string{"builder", "fix", "it"}},
		{[]string{"builder", "--", "--lines", "3"}, 40, false, []string{"builder", "--lines", "3"}},
	} {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		lines := fs.Int("lines", 40, "")
		noEnter := fs.Bool("no-enter", false, "")
		pos, err := parseArgs(fs, c.args)
		if err != nil || *lines != c.lines || *noEnter != c.enter || !slices.Equal(pos, c.pos) {
			t.Errorf("%q: %q, lines %d, no-enter %v, %v", c.args, pos, *lines, *noEnter, err)
		}
	}
}

func TestTabClientFromEnv(t *testing.T) {
	t.Setenv("CLAUDE_MUX_HOOK", "http://127.0.0.1:5/hook/tok/t1")
	c, err := tabClientFromEnv()
	if err != nil || c.base != "http://127.0.0.1:5/cli/tok" || c.self != "t1" {
		t.Fatalf("%+v %v", c, err)
	}
	for _, bad := range []string{"http://[::1", "http://127.0.0.1:5/other/tok/t1", "%zz"} {
		t.Setenv("CLAUDE_MUX_HOOK", bad)
		if _, err := tabClientFromEnv(); err == nil {
			t.Errorf("%q: took it", bad)
		}
	}
}
