package main

import (
	"testing"

	"golang.org/x/sys/windows/registry"
)

// useTestRunName: the tests work on their own Run entry, never on F1 Party's real one.
func useTestRunName(t *testing.T) {
	t.Helper()
	old := runName
	runName = "F1 Party test " + t.Name()
	clean := func() {
		for _, key := range []string{runKey, approvedKey} {
			if k, err := registry.OpenKey(registry.CURRENT_USER, key, registry.SET_VALUE); err == nil {
				_ = k.DeleteValue(runName)
				k.Close()
			}
		}
	}
	clean()
	t.Cleanup(func() { clean(); runName = old })
}

func TestStartupExe(t *testing.T) {
	for cmd, want := range map[string]string{
		`"C:\Program Files\F1 Party\F1Party.exe" --startup`: `C:\Program Files\F1 Party\F1Party.exe`,
		`C:\Apps\F1Party.exe --startup`:                     `C:\Apps\F1Party.exe`,
		`"C:\broken`:                                        "",
	} {
		if got := startupExe(cmd); got != want {
			t.Errorf("startupExe(%q) = %q, want %q", cmd, got, want)
		}
	}
	// a path with spaces comes back whole from the command F1 Party writes
	exe := `C:\Users\Some One\AppData\Local\Programs\F1 Party\F1Party.exe`
	if got := startupExe(startupCommand(exe)); got != exe {
		t.Errorf("round trip: %q", got)
	}
}

// On, off, and Windows' own switch: F1 Party reports it but doesn't turn it back on.
func TestStartupSetAndState(t *testing.T) {
	useTestRunName(t)
	if on, _ := startupState(); on {
		t.Fatal("on before it was set")
	}
	if err := startupSet(true); err != nil {
		t.Fatal(err)
	}
	self, _ := selfPath()
	if on, blocked := startupState(); !on || blocked {
		t.Fatalf("after on: on %v, blocked %v", on, blocked)
	}
	if got := startupExe(startupEntry()); got != self {
		t.Errorf("entry starts %q, want %q", got, self)
	}
	if !hasStartupArg([]string{"x", startupArg}) {
		t.Error("no --startup")
	}
	// Task Manager switched it off: 03 + a time
	k, _, err := registry.CreateKey(registry.CURRENT_USER, approvedKey, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	_ = k.SetBinaryValue(runName, []byte{3, 0, 0, 0, 1, 2, 3, 4, 5, 6, 7, 8})
	k.Close()
	if on, blocked := startupState(); !on || !blocked {
		t.Fatalf("switched off by Windows: on %v, blocked %v", on, blocked)
	}
	startupRefresh() // must not turn it back on
	if !startupBlocked() {
		t.Error("refresh changed Windows' own switch")
	}
	if err := startupSet(false); err != nil {
		t.Fatal(err)
	}
	if on, _ := startupState(); on {
		t.Error("still on after off")
	}
	if err := startupSet(false); err != nil { // off twice: fine
		t.Fatal(err)
	}
}

// Moved: the entry follows when its program is gone; another copy that still exists is left alone; no entry
// is never added.
func TestStartupRefresh(t *testing.T) {
	useTestRunName(t)
	startupRefresh()
	if startupEntry() != "" {
		t.Fatal("refresh added an entry")
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	self, _ := selfPath()
	_ = k.SetStringValue(runName, startupCommand(`C:\gone\nowhere\F1Party.exe`))
	startupRefresh()
	if got := startupExe(startupEntry()); got != self {
		t.Errorf("moved: entry starts %q, want %q", got, self)
	}
	other := `C:\Windows\System32\notepad.exe` // exists
	_ = k.SetStringValue(runName, startupCommand(other))
	startupRefresh()
	if got := startupExe(startupEntry()); got != other {
		t.Errorf("other copy replaced: %q", got)
	}
}
