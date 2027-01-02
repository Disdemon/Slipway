package controlplane

import "testing"

func TestTerminalEscapes(t *testing.T) {
	for in, want := range map[string]string{
		"plain [32m text\n": "plain [32m text\n", // what somebody wrote
		"\x1b[1;32m✓\x1b[0m built in \x1b[38;5;208m2s\x1b[m": "✓ built in 2s",
		"\x1b[?25l\x1b[2K\x1b[1Gdone":                        "done",
		"\x1b]8;;https://x.test\x07link\x1b]8;;\x1b\\ here":  "link here",
		"\x1b]0;title\x07run":                                "run",
		"cut off \x1b[3":                                     "cut off [3",
	} {
		if got := cleanLog(in); got != want {
			t.Errorf("a build log of %q reads %q", in, got)
		}
		if got := cleanLine(in); got != want && in != "plain [32m text\n" {
			t.Errorf("the line %q reads %q", in, got)
		}
	}
	if got := cleanMessage("\x1b[31mno space\x1b[0m\nleft"); got != "no space left" {
		t.Errorf("the message reads %q", got)
	}
	if got := clean("web\x1b[31m-1"); got != "web-1" {
		t.Errorf("the name reads %q", got)
	}
}
