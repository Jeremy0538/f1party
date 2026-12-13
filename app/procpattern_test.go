//go:build !windows

package main

import (
	"regexp"
	"strings"
	"testing"
)

// The Linux process patterns match the program (a process's first argument), also in a folder with spaces,
// not files named after it among the other arguments.
func TestProcPatterns(t *testing.T) {
	cases := []struct {
		pat, args string // args: the command line's arguments, separated by "|"
		want      bool
	}{
		{uf1Pattern, "/opt/ultimate-f1viewer/ultimate-f1viewer|--no-sandbox", true},
		{uf1Pattern, "/tmp/.mount_UltimaAbc/uf1", true},
		{uf1Pattern, "ultimate-f1viewer-with-f1mv", true},
		{uf1Pattern, "/home/me/My Apps/ultimate-f1viewer|--no-sandbox", true},
		{uf1Pattern, "nvim|/home/me/notes/uf1", false},
		{uf1Pattern, "less|uf1", false},
		{uf1Pattern, "/usr/bin/vim|/home/me/My Apps/uf1", false},
		{mvPattern, "/opt/MultiViewer/multiviewer|--flag", true},
		{mvPattern, "/usr/bin/multiviewer-for-f1", true},
		{mvPattern, "f1multiviewer", true},
		{mvPattern, "/home/me/My Apps/multiviewer", true},
		{mvPattern, "bash|/home/me/scripts/multiviewer_launch.sh", false},
		{mvPattern, "vim|/tmp/multiviewer", false},
		{mvPattern, "/usr/bin/vim|/home/me/My Apps/multiviewer", false},
	}
	for _, c := range cases {
		cmdline := []byte(strings.ReplaceAll(c.args, "|", "\x00") + "\x00")
		if got := argv0Matches(regexp.MustCompile(c.pat), cmdline); got != c.want {
			t.Errorf("%s on %q: %v, want %v", c.pat, c.args, got, c.want)
		}
	}
}
