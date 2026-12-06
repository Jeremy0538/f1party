package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func tempMeasureDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	t.Setenv("APPDATA", d)         // Windows settings folder
	t.Setenv("XDG_CONFIG_HOME", d) // Linux
	t.Setenv("HOME", d)            // macOS
	dir, err := measureDir()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func readMeasureLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var v map[string]any
		if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
			t.Fatalf("not JSON: %q", sc.Text())
		}
		out = append(out, v)
	}
	return out
}

// Off: nothing is written and no file is made. On: a header, the lines, and a stop line at the end.
func TestMeasureOnOff(t *testing.T) {
	dir := tempMeasureDir(t)
	measure(map[string]any{"t": "gap"})
	measureCorrection("seek", "gap too big", 1, false, nil)
	if files, _ := filepath.Glob(filepath.Join(dir, "*")); len(files) != 0 {
		t.Fatalf("off, but files were made: %v", files)
	}
	measureSet(true)
	path := mlog.path
	var g guestMeasure
	d := 0.42
	g.tick("In sync", &d, false, false, false, true)
	g.tick("In sync", &d, false, false, false, true) // within the same second: not written
	measureCorrection("seek", "gap too big", 1.234, false, map[string]any{"gap": 0.9})
	measureSet(false)
	lines := readMeasureLines(t, path)
	kinds := []string{}
	for _, l := range lines {
		kinds = append(kinds, l["t"].(string))
	}
	want := []string{"header", "gap", "correction", "stop"}
	if len(kinds) != len(want) {
		t.Fatalf("lines %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("lines %v, want %v", kinds, want)
		}
	}
	if lines[0]["version"] == nil || lines[0]["os"] == nil || lines[0]["cores"] == nil {
		t.Errorf("header misses fields: %v", lines[0])
	}
	if lines[1]["gap"] != 0.42 || lines[1]["kind"] != "replay" {
		t.Errorf("gap line: %v", lines[1])
	}
	if lines[2]["jump"] != 1.23 || lines[2]["why"] != "gap too big" || lines[2]["gap"] != 0.9 {
		t.Errorf("correction line: %v", lines[2])
	}
}

// A log stops at its size limit with a "full" line and never grows past it.
func TestMeasureFull(t *testing.T) {
	tempMeasureDir(t)
	measureSet(true)
	defer measureSet(false)
	big := string(make([]byte, 2000))
	for i := 0; i < measureMaxBytes/1000; i++ {
		measure(map[string]any{"t": "x", "pad": big})
	}
	mlog.mu.Lock()
	full, size := mlog.full, mlog.size
	mlog.mu.Unlock()
	if !full || size > measureMaxBytes {
		t.Fatalf("full %v, size %d", full, size)
	}
}

// Logs older than 14 days are removed when recording starts; newer ones stay.
func TestMeasureClean(t *testing.T) {
	dir := tempMeasureDir(t)
	_ = os.MkdirAll(dir, 0o700)
	old, young := filepath.Join(dir, "measure-old.jsonl"), filepath.Join(dir, "measure-young.jsonl")
	_ = os.WriteFile(old, []byte("{}\n"), 0o600)
	_ = os.WriteFile(young, []byte("{}\n"), 0o600)
	past := time.Now().Add(-15 * 24 * time.Hour)
	_ = os.Chtimes(old, past, past)
	measureSet(true)
	measureSet(false)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("old log still there")
	}
	if _, err := os.Stat(young); err != nil {
		t.Error("young log removed")
	}
}

// Why an automatic correction comes: the host paused, played or skipped, or the gap simply grew.
func TestHostMoved(t *testing.T) {
	var g guestMeasure
	if w := g.hostMoved(100, false); w != "gap too big" {
		t.Errorf("first tick: %q", w)
	}
	g.seen(100, false)
	if w := g.hostMoved(100.1, false); w != "gap too big" {
		t.Errorf("steady: %q", w)
	}
	if w := g.hostMoved(160, false); w != "host skipped" {
		t.Errorf("jump: %q", w)
	}
	if w := g.hostMoved(100, true); w != "host paused" {
		t.Errorf("pause: %q", w)
	}
	g.seen(100, true)
	if w := g.hostMoved(100, false); w != "host played" {
		t.Errorf("play: %q", w)
	}
}

// The load of this process can be read (Windows and Linux).
func TestProcTreeCPU(t *testing.T) {
	c := procTreeCPU()
	if !c.ok || c.memSelf <= 0 {
		t.Fatalf("no reading: %+v", c)
	}
}

// A process that ends between two samples must not make the CPU of the rest negative (PR #39 review).
func TestCPUSinceProcessEnds(t *testing.T) {
	prev := map[int]time.Duration{1: 120 * time.Second, 2: 5 * time.Second}
	now := map[int]time.Duration{2: 6 * time.Second, 3: 2 * time.Second} // 1 ended, 3 is new
	if got := cpuSince(now, prev); got != 3*time.Second {
		t.Fatalf("cpuSince = %v, want 3s", got)
	}
}
