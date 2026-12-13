package main

// Start with Windows (#26): Settings → You and party → Start F1 Party when you sign in. An entry in the
// user's own Run key (no administrator rights) starts F1 Party with --startup: quietly, in the tray only,
// without opening MultiViewer or a party. Windows' own switch (Task Manager → Startup apps) is respected:
// F1 Party never turns it back on, it only says that Windows has it off.

import (
	"errors"
	"os"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const (
	runKey      = `Software\Microsoft\Windows\CurrentVersion\Run`
	approvedKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`
)

// runName: the entry's name (the installer's uninstall removes it by this name; tests use another).
var runName = "F1 Party"

func startupSupported() bool { return true }

// startupCommand: what the Run entry starts (the path quoted: it may hold spaces).
func startupCommand(exe string) string { return `"` + exe + `" ` + startupArg }

// startupExe: the program a Run entry starts ("" when it can't be read).
func startupExe(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if rest, ok := strings.CutPrefix(cmd, `"`); ok {
		if i := strings.IndexByte(rest, '"'); i >= 0 {
			return rest[:i]
		}
		return ""
	}
	exe, _, _ := strings.Cut(cmd, " ")
	return exe
}

// startupEntry: the Run entry's command ("" when there is none).
func startupEntry() string {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, err := k.GetStringValue(runName)
	if err != nil {
		return ""
	}
	return v
}

// startupBlocked: Windows has the entry switched off (Task Manager → Startup apps, or Settings → Apps →
// Startup). Its StartupApproved value starts with an odd byte then (02/06 on, 03/07 off).
func startupBlocked() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, approvedKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	b, _, err := k.GetBinaryValue(runName)
	return err == nil && len(b) > 0 && b[0]&1 == 1
}

// startupState: whether F1 Party starts when you sign in, and whether Windows has that switched off.
func startupState() (on, blocked bool) {
	if startupEntry() == "" {
		return false, false
	}
	return true, startupBlocked()
}

// startupSet adds or removes the Run entry (only this user's: no administrator rights needed).
func startupSet(on bool) error {
	if !on {
		k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
		if err != nil {
			return nil // no Run key: nothing to remove
		}
		defer k.Close()
		if err := k.DeleteValue(runName); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return err
		}
		return nil
	}
	exe, err := selfPath()
	if err != nil {
		return err
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(runName, startupCommand(exe))
}

// startupRefresh (at every start): when the entry points to a program that is no longer there (F1 Party
// was moved), it points to this one again. An entry for another copy that still exists is left alone, and
// one that isn't there is never added.
func startupRefresh() {
	cmd := startupEntry()
	if cmd == "" {
		return
	}
	exe, err := selfPath()
	if err != nil || strings.EqualFold(startupExe(cmd), exe) {
		return
	}
	if old := startupExe(cmd); old != "" {
		if _, err := os.Stat(old); err == nil {
			return
		}
	}
	_ = startupSet(true)
}
