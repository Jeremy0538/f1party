package main

import (
	"os"
	"strings"
	"testing"
)

// The version being worked on needs its What's new (it becomes the release notes too).
func TestVersionHasNews(t *testing.T) {
	b, err := os.ReadFile("../VERSION")
	if err != nil {
		t.Fatal(err)
	}
	v := strings.TrimSpace(string(b))
	for _, n := range whatsNew {
		if n.Version == v {
			return
		}
	}
	t.Errorf("app/whatsnew.go has no entry for %s (VERSION)", v)
}

// Test builds show the news of the version they lead up to once; the release shows it again.
func TestNewsForTestBuilds(t *testing.T) {
	old := version
	defer func() { version = old }()
	for _, c := range []struct {
		version, seen string
		want          bool
	}{
		{"1.21.0-test.1", "1.20.0", true}, {"1.21.0-test.2", "1.21.0-test.1", false},
		{"1.21.0", "1.21.0-test.2", true}, {"1.21.0", "1.21.0", false}, {"1.21.0", "1.20.0", true},
	} {
		version = c.version
		if got := welcomeFor(config{SeenVersion: c.seen, Name: "x"}) != nil; got != c.want {
			t.Errorf("%s after %s: news %v", c.version, c.seen, got)
		}
	}
}

func TestTestBuildVersions(t *testing.T) {
	for v, want := range map[string]bool{"1.17.0": false, "1.17.1": false, "1.23.0-test.1": true, "1.23.4-test.12": true, "1.23.0-dev": false, "dev": false} {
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
		{"1.18.0-test.2", "1.18.0-test.1", true, true}, // the next test build
		{"1.18.0", "1.18.0-test.2", true, true},        // the release after its test builds
		{"1.18.0-test.1", "1.17.6", true, true},        // from a test build of before 1.23
		{"1.17.0", "1.18.0-test.2", false, true},       // test builds off: back to stable, lower number
		{"1.17.0", "1.18.0-test.2", true, false},       // test builds on: no step back
		{"1.17.1", "1.17.0", false, true},              // a patch is a release for everyone
		{"1.16.0", "1.17.0", false, false}, // never back from a stable release
	}
	for _, c := range cases {
		if got := wantUpdate(c.found, c.running, c.test); got != c.want {
			t.Errorf("wantUpdate(%s, %s, %v) = %v", c.found, c.running, c.test, got)
		}
	}
}
