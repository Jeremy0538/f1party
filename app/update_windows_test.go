package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The swap while the old program runs (Windows locks a running exe): a good one takes over, one Windows refuses to
// start puts the old one back. The programs are copies of this test itself.
func TestSwapExeWindows(t *testing.T) {
	me, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	prog := append(bytes.Clone(me), "new"...) // still a program, but not the same file
	for _, c := range []struct {
		name string
		body []byte
		ok   bool
	}{{"good", prog, true}, {"can't start", []byte("not a program"), false}} {
		t.Run(c.name, func(t *testing.T) {
			self := filepath.Join(t.TempDir(), "F1Party.exe")
			if err := os.WriteFile(self, me, 0o755); err != nil {
				t.Fatal(err)
			}
			run := exec.Command(self, "-test.run=^TestWaitForExit$")
			run.Env = append(os.Environ(), "F1PARTY_TEST_SLEEP=1")
			if err := run.Start(); err != nil {
				t.Fatal(err)
			}
			fakeGitHub(t, "1.24.0", nil, map[string]string{"/releases/download/v1.24.0/" + updateExe: string(c.body)})
			err := swapExe(&Update{Version: "1.24.0", exeSum: fmt.Sprintf("%x", sha256.Sum256(c.body))}, self, func(int) {})
			run.Wait() // or its folder can't be removed
			got, _ := os.ReadFile(self)
			if want := map[bool][]byte{true: prog, false: me}[c.ok]; (err == nil) != c.ok || !bytes.Equal(got, want) {
				t.Fatalf("err %v, right program in place: %v", err, bytes.Equal(got, want))
			}
		})
	}
}
