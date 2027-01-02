//go:build windows

package edge

import (
	"os"
	"os/exec"
	"testing"
)

// A refused focus request ended the process, so the call runs in a child process.
func TestRefusedFocusDoesNotExit(t *testing.T) {
	if os.Getenv("FOCUS_CHILD") == "1" {
		e := NewChromium()
		e.controller = &ICoreWebView2Controller{vtbl: &_ICoreWebView2ControllerVtbl{
			MoveFocus: NewComProc(func(this, reason uintptr) uintptr { return 0x80070057 }), // E_INVALIDARG
		}}
		e.Focus()
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRefusedFocusDoesNotExit$")
	cmd.Env = append(os.Environ(), "FOCUS_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("a refused focus request ended the process: %v\n%s", err, out)
	}
}
