package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The update check offers a release only when its tag is newer than this build's version.
func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"1.1.0", "1.0.0", 1}, {"1.0.0", "1.0.0", 0}, {"1.0.0", "1.1.0", -1},
		{"1.10.0", "1.9.0", 1}, {"2.0.0", "1.99.99", 1}, {"1.0.1", "1.0.0", 1},
		{"1.23.0-test.1", "1.22.0", 1}, {"1.23.0-test.1", "1.23.0", -1}, {"1.23.0-test.10", "1.23.0-test.9", 1}, {"1.23.0-test.2", "1.23.0-test.2", 0},
	} {
		if got := compareVersions(c.a, c.b); (got > 0) != (c.want > 0) || (got < 0) != (c.want < 0) {
			t.Errorf("compareVersions(%q, %q) = %d, want sign %d", c.a, c.b, got, c.want)
		}
	}
}

// fakeGitHub serves the pages the update check reads: the latest link, the feed and the release files.
func fakeGitHub(t *testing.T, latest string, feed []string, files map[string]string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/releases/latest":
			http.Redirect(w, r, "/releases/tag/v"+latest, http.StatusFound)
		case r.URL.Path == "/releases.atom":
			fmt.Fprint(w, `<feed xmlns="http://www.w3.org/2005/Atom"><id>tag:github.com,2008:https://github.com/x/f1party/releases</id>`)
			for _, v := range feed {
				fmt.Fprintf(w, "<entry><id>tag:github.com,2008:Repository/1/%s</id></entry>", v)
			}
			fmt.Fprint(w, "</feed>")
		case files[r.URL.Path] != "":
			fmt.Fprint(w, files[r.URL.Path])
		default:
			http.NotFound(w, r)
		}
	}))
	old := githubRepo
	githubRepo = srv.URL
	t.Cleanup(func() { githubRepo = old; srv.Close() })
}

func TestNewestVersion(t *testing.T) {
	fakeGitHub(t, "1.23.0", []string{"v1.24.0-test.9", "v1.24.0-test.10", "nightly", "v1.22.0"}, nil)
	for _, c := range []struct {
		test, only bool
		want       string
	}{{false, false, "1.23.0"}, {true, false, "1.24.0-test.10"}, {true, true, "1.24.0-test.10"}} {
		if got, err := newestVersion(c.test, c.only); err != nil || got != c.want {
			t.Errorf("newestVersion(%v, %v) = %q, %v; want %q", c.test, c.only, got, err, c.want)
		}
	}
	// the release is out but no longer in the feed, behind its test builds
	fakeGitHub(t, "1.24.0", []string{"v1.24.0-test.10"}, nil)
	if got, _ := newestVersion(true, false); got != "1.24.0" {
		t.Errorf("a tester gets %q, want the release 1.24.0", got)
	}
}

// A release whose files are still uploading is only a link; once they are there it can be installed.
func TestUpdateWithoutFilesYet(t *testing.T) {
	fakeGitHub(t, "1.24.0", nil, nil)
	if u, err := updateTo("1.24.0"); err != nil || u.Auto {
		t.Fatalf("without files: %+v, %v", u, err)
	}
	if updateExe == "" {
		return // no self-update on this system
	}
	fakeGitHub(t, "1.24.0", nil, map[string]string{"/releases/download/v1.24.0/checksums.txt": strings.Repeat("AB", 32) + "  " + updateExe + "\n"})
	if u, err := updateTo("1.24.0"); err != nil || !u.Auto || u.exeSum != strings.Repeat("ab", 32) {
		t.Fatalf("with files: %+v, %v", u, err)
	}
}

// The swap on Linux, with small scripts as the programs: a good one takes over and is started; a damaged one, one
// that doesn't run here and one that can't start leave the old program in place.
func TestSwapExe(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses shell scripts")
	}
	const v = "1.24.0"
	good := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo " + v + "; else echo \"$@\" > \"$0.started\"; fi\n"
	for _, c := range []struct {
		name, body, sum string
		ok              bool
	}{
		{"good", good, "", true},
		{"damaged", good, strings.Repeat("0", 64), false},
		{"doesn't run", "#!/bin/sh\necho missing library >&2; exit 127\n", "", false},
		// says its version, then is gone when it has to start for real
		{"can't start", "#!/bin/sh\necho " + v + "\nsed -i '1s|.*|#!/nowhere|' \"$0\"\n", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			self := filepath.Join(t.TempDir(), "f1party")
			if err := os.WriteFile(self, []byte("old"), 0o755); err != nil {
				t.Fatal(err)
			}
			sum := c.sum
			if sum == "" {
				sum = fmt.Sprintf("%x", sha256.Sum256([]byte(c.body)))
			}
			fakeGitHub(t, v, nil, map[string]string{"/releases/download/v" + v + "/" + updateExe: c.body})
			last := 0
			err := swapExe(&Update{Version: v, exeSum: sum}, self, func(n int) { last = n })
			got, _ := os.ReadFile(self)
			if last != 100 {
				t.Errorf("progress stopped at %d%%", last)
			}
			if _, e := os.Stat(filepath.Join(filepath.Dir(self), updateNew)); e == nil {
				t.Error("the download is still there")
			}
			if !c.ok {
				if err == nil || string(got) != "old" {
					t.Fatalf("err %v, program now %q", err, got)
				}
				return
			}
			if err != nil || string(got) != c.body {
				t.Fatalf("err %v, program now %q", err, got)
			}
			want := fmt.Sprintf("--after-update %d\n", os.Getpid())
			for i := 0; ; i++ {
				if b, _ := os.ReadFile(self + ".started"); string(b) == want {
					break
				} else if i > 100 {
					t.Fatalf("not started with %q but %q", want, b)
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}

// (the program that runs for a moment is this test itself, so it works on Windows too)
func TestWaitForExit(t *testing.T) {
	if os.Getenv("F1PARTY_TEST_SLEEP") != "" {
		time.Sleep(time.Second)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestWaitForExit$")
	cmd.Env = append(os.Environ(), "F1PARTY_TEST_SLEEP=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go cmd.Wait()
	start := time.Now()
	waitForExit(cmd.Process.Pid, 20*time.Second)
	if d := time.Since(start); d < 800*time.Millisecond || d > 15*time.Second {
		t.Errorf("waited %v for a process of 1 s", d)
	}
}

// F1 Party started again while it downloads an update (an invite link): the download stays.
func TestSecondStartKeepsDownload(t *testing.T) {
	self, err := selfPath()
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(filepath.Dir(self), updateNew)
	if err := os.WriteFile(f, []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f)
	afterUpdate(nil)
	if _, err := os.Stat(f); err != nil {
		t.Errorf("the download is gone: %v", err)
	}
}
