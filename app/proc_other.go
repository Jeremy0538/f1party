//go:build !windows

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

func detach(cmd *exec.Cmd) {}

// processRunning is only needed on Windows (killApp asks first and ends what stays there).
func processRunning(string) bool { return false }

// runningPath: the program of a running app whose program (first word) matches pattern ("" when it doesn't
// run, or on macOS). For an AppImage that is the .AppImage file itself (its APPIMAGE variable), not the copy
// it runs from.
func runningPath(_, pattern string) string {
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	re := regexp.MustCompile(pattern)
	for _, d := range dirs {
		b, err := os.ReadFile(filepath.Join(d, "cmdline"))
		if err != nil || len(b) == 0 {
			continue
		}
		args := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
		if strings.Contains(strings.Join(args, " "), "--type=") || !re.MatchString(args[0]) {
			continue // Electron's helper processes, or something else
		}
		if env, err := os.ReadFile(filepath.Join(d, "environ")); err == nil {
			for _, kv := range strings.Split(string(env), "\x00") {
				if v, ok := strings.CutPrefix(kv, "APPIMAGE="); ok && v != "" {
					return v
				}
			}
		}
		if p, err := os.Readlink(filepath.Join(d, "exe")); err == nil && !strings.HasPrefix(p, "/tmp/") {
			return p
		}
	}
	return ""
}

// argv0Matches: the program of a process (its first argument, from /proc/<pid>/cmdline) matches re. Only the
// program counts, also when its path has spaces; a file of that name among the other arguments doesn't.
func argv0Matches(re *regexp.Regexp, cmdline []byte) bool {
	if len(cmdline) == 0 {
		return false
	}
	argv0, _, _ := bytes.Cut(cmdline, []byte{0})
	return re.Match(argv0)
}

// signalProgram sends sig to every process whose program matches pattern (Linux, as pkill -f did, but on the
// program only). It says whether there was one.
func signalProgram(pattern string, sig syscall.Signal) bool {
	re := regexp.MustCompile(pattern)
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	self := os.Getpid()
	found := false
	for _, d := range dirs {
		pid, err := strconv.Atoi(filepath.Base(d))
		if err != nil || pid == self {
			continue
		}
		b, err := os.ReadFile(filepath.Join(d, "cmdline"))
		if err != nil || !argv0Matches(re, b) {
			continue
		}
		if syscall.Kill(pid, sig) == nil {
			found = true
		}
	}
	return found
}
