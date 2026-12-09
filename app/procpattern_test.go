package main

import (
	"regexp"
	"testing"
)

// The Linux process patterns match the program (the first word of the command line), not files named after it.
func TestProcPatterns(t *testing.T) {
	cases := []struct {
		pat, cmd string
		want     bool
	}{
		{uf1Pattern, "/opt/ultimate-f1viewer/ultimate-f1viewer --no-sandbox", true},
		{uf1Pattern, "/tmp/.mount_UltimaAbc/uf1", true},
		{uf1Pattern, "ultimate-f1viewer-with-f1mv", true},
		{uf1Pattern, "nvim /home/me/notes/uf1", false},
		{uf1Pattern, "less uf1 ", false},
		{mvPattern, "/opt/MultiViewer/multiviewer --flag", true},
		{mvPattern, "/usr/bin/multiviewer-for-f1", true},
		{mvPattern, "f1multiviewer", true},
		{mvPattern, "bash /home/me/scripts/multiviewer_launch.sh", false},
		{mvPattern, "vim /tmp/multiviewer", false},
	}
	for _, c := range cases {
		if got := regexp.MustCompile(c.pat).MatchString(c.cmd); got != c.want {
			t.Errorf("%s on %q: %v, want %v", c.pat, c.cmd, got, c.want)
		}
	}
}
