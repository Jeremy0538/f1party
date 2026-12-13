package main

import (
	"testing"
	"time"
)

// An opened invite link wins over the automatic rejoin of the last party, also when the rejoin comes later
// (macOS hands the link over while the app starts).
func TestRejoinAfterInviteLink(t *testing.T) {
	d := t.TempDir()
	t.Setenv("APPDATA", d)
	t.Setenv("XDG_CONFIG_HOME", d)
	t.Setenv("HOME", d)
	saveConfig(config{Last: &lastParty{Code: "OLDCODE", At: time.Now().Unix()}})
	defer func() { explicitJoinMu.Lock(); explicitJoin = false; explicitJoinMu.Unlock() }()
	markExplicitJoin()
	p := &Party{st: Status{Mode: "idle"}}
	rejoinLast(p)
	if s := p.Snapshot(); s.Mode != "idle" || s.Code != "" {
		t.Fatalf("rejoined %q (%s) after an invite link", s.Code, s.Mode)
	}
}
