package main

import "testing"

func TestTestBuildVersions(t *testing.T) {
	for v, want := range map[string]bool{"1.17.0": false, "1.17.1": true, "1.17.12": true, "1.17": false, "dev": false} {
		if isTestBuild(v) != want {
			t.Errorf("isTestBuild(%q) = %v", v, !want)
		}
	}
	cases := []struct {
		found, running string
		test, want     bool
	}{
		{"1.18.0", "1.17.0", false, true},  // a normal update
		{"1.17.0", "1.17.0", false, false}, // up to date
		{"1.17.2", "1.17.1", true, true},   // the next test build
		{"1.17.0", "1.17.2", false, true},  // test builds off: back to stable, lower number
		{"1.17.0", "1.17.2", true, false},  // test builds on: no step back
		{"1.16.0", "1.17.0", false, false}, // never back from a stable release
	}
	for _, c := range cases {
		if got := wantUpdate(c.found, c.running, c.test); got != c.want {
			t.Errorf("wantUpdate(%s, %s, %v) = %v", c.found, c.running, c.test, got)
		}
	}
}
