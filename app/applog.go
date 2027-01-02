package main

// A log file per day in the config folder (f1party/logs/f1party-YYYY-MM-DD.log, the last 7 days kept), so what
// went wrong during a session can be looked at afterwards. Everything log.Printf writes goes there too.

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"time"
)

func openLog() {
	dir, err := os.UserConfigDir()
	if err != nil {
		return
	}
	dir = filepath.Join(dir, "f1party", "logs")
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	old, _ := filepath.Glob(filepath.Join(dir, "f1party-*.log"))
	sort.Strings(old)
	for len(old) > 6 {
		_ = os.Remove(old[0])
		old = old[1:]
	}
	f, err := os.OpenFile(filepath.Join(dir, "f1party-"+time.Now().Format("2006-01-02")+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	log.SetOutput(io.MultiWriter(f, os.Stderr)) // the file first: without a console stderr fails and ends the write
	_ = debug.SetCrashOutput(f, debug.CrashOptions{}) // a crash goes in the log too: on Windows nobody sees stderr
	log.SetFlags(log.Ltime | log.Lmicroseconds)
	log.Printf("---- F1 Party %s started", version)
}

// statusKind: a status without its numbers ("Behind the host by 1.2 s" and "… 1.4 s" are the same kind), so
// only real changes are logged.
var digitsRe = regexp.MustCompile(`[0-9.,−-]+`)

func statusKind(s string) string { return digitsRe.ReplaceAllString(s, "#") }
