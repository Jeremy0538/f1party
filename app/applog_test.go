package main

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Started from the Start menu there is no stderr: the log file must still be written.
func TestLogFileWithoutConsole(t *testing.T) {
	dir, err := os.MkdirTemp("", "f1party-log") // not t.TempDir: Windows can't remove a log that is still open
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	old, flags := os.Stderr, log.Flags()
	t.Cleanup(func() { os.Stderr = old; log.SetOutput(old); log.SetFlags(flags) })
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	w.Close()
	os.Stderr = w
	openLog()
	files, _ := filepath.Glob(filepath.Join(dir, "f1party", "logs", "*.log"))
	if len(files) != 1 {
		t.Fatalf("log files: %v", files)
	}
	if b, _ := os.ReadFile(files[0]); !strings.Contains(string(b), "started") {
		t.Fatalf("the log file is empty: %q", b)
	}
}
