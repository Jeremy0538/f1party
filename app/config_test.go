package main

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// Saving over an existing settings file (temp file + rename) keeps the newest settings, also on Windows.
func TestSaveConfigOverwrites(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())         // Windows settings folder
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // Linux
	t.Setenv("HOME", t.TempDir())            // macOS
	for _, name := range []string{"first", "second", "third"} {
		updateConfig(func(c *config) { c.Name = name })
		if got := loadConfig().Name; got != name {
			t.Fatalf("after saving %q the file says %q", name, got)
		}
	}
}

// A damaged settings file is never written over: it is kept aside, and the last good copy takes its place,
// so saving works again (a damaged file once blocked every save: no relay id, "Bad request").
func TestDamagedConfigIsKeptAndRecovered(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	updateConfig(func(c *config) { c.Name = "kept"; c.Webhook = "x" })
	id := persistentID()
	p, _ := configPath()
	damaged := []byte(`{"name":"kept","webhook":"x"`) // cut off
	if err := os.WriteFile(p, damaged, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := loadConfig(); got.Name != "kept" || got.MemberID != id {
		t.Fatalf("reading a damaged file should give the last good copy, got %+v", got)
	}
	if err := updateConfig(func(c *config) { c.TestBuilds = true }); err != nil {
		t.Fatal(err)
	}
	c := loadConfig()
	if !c.TestBuilds || c.Name != "kept" || c.Webhook != "x" || persistentID() != id {
		t.Fatalf("not recovered from the last good copy: %+v", c)
	}
	aside, _ := filepath.Glob(p + ".damaged-*")
	if len(aside) != 1 {
		t.Fatalf("damaged file not kept aside: %v", aside)
	}
	if b, _ := os.ReadFile(aside[0]); string(b) != string(damaged) {
		t.Fatalf("damaged file changed: %s", b)
	}
}

// A save that fails after the damage was found leaves the file and its backup, so the next save recovers.
func TestFailedRecoverySaveStaysRetryable(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	updateConfig(func(c *config) { c.Name = "kept" })
	p, _ := configPath()
	os.WriteFile(p, []byte(`{"name":`), 0o644)
	os.Mkdir(p+".tmp", 0o755) // the temporary file can't be written: the save fails
	os.WriteFile(filepath.Join(p+".tmp", "x"), nil, 0o644)
	if err := updateConfig(func(c *config) { c.TestBuilds = true }); err == nil {
		t.Skip("this system wrote the file anyway")
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("the settings file is gone after a failed save: %v", err)
	}
	os.RemoveAll(p + ".tmp")
	if err := updateConfig(func(c *config) { c.TestBuilds = true }); err != nil {
		t.Fatal(err)
	}
	if c := loadConfig(); c.Name != "kept" || !c.TestBuilds {
		t.Fatalf("recovered settings lost: %+v", c)
	}
}

// No last good copy (a file from before backups): start fresh, with a working id, instead of getting stuck.
func TestDamagedConfigWithoutBackupStartsFresh(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	p, _ := configPath()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(`{"name":`), 0o644); err != nil {
		t.Fatal(err)
	}
	if id := persistentID(); !regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(id) {
		t.Fatalf("no usable id after a damaged file: %q", id)
	}
	if err := updateConfig(func(c *config) { c.Name = "new" }); err != nil || loadConfig().Name != "new" {
		t.Fatalf("saving still blocked: %v", err)
	}
}

// One value of the wrong type (written by another version): keep the rest instead of starting over.
func TestConfigWithWrongTypeKeepsTheRest(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	p, _ := configPath()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(`{"name":"Stan","memberId":"0123456789ab","testBuilds":"yes"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := updateConfig(func(c *config) { c.TestBuilds = true }); err != nil {
		t.Fatal(err)
	}
	if c := loadConfig(); c.Name != "Stan" || c.MemberID != "0123456789ab" || !c.TestBuilds {
		t.Fatalf("lost settings: %+v", c)
	}
}
