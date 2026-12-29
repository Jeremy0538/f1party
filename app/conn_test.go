package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// connectTo runs a guest's relay connection for d against a relay that does serve with each connection, and
// counts the connections.
func connectTo(t *testing.T, d time.Duration, serve func(context.Context, *websocket.Conn)) int64 {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		n.Add(1)
		serve(r.Context(), c)
	}))
	defer srv.Close()
	old := relayURL
	relayURL = "ws" + strings.TrimPrefix(srv.URL, "http")
	defer func() { relayURL = old }()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	NewParty("Guest", "").connLoop(ctx, "guest", "ABCDE", "Guest")
	return n.Load()
}

// A relay that hangs up at once isn't asked again without a pause.
func TestReconnectPauses(t *testing.T) {
	n := connectTo(t, 3500*time.Millisecond, func(_ context.Context, c *websocket.Conn) { c.Close(4002, "This party is full") })
	if n != 3 { // at once, after 1 s and after 2 s more
		t.Errorf("%d connections in 3.5 s, want 3", n)
	}
}

// A line on which nothing comes back any more is dropped and made again.
func TestDeadLineReconnects(t *testing.T) {
	old := relayQuiet
	relayQuiet = 500 * time.Millisecond
	defer func() { relayQuiet = old }()
	silent := func(ctx context.Context, c *websocket.Conn) {
		for {
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
		}
	}
	if n := connectTo(t, 2200*time.Millisecond, silent); n != 2 {
		t.Errorf("%d connections to a silent relay, want 2", n)
	}
}

// A crash is written to the log file.
func TestCrashInLog(t *testing.T) {
	if os.Getenv("F1PARTY_TEST_CRASH") != "" {
		openLog()
		go func() { panic("test crash") }()
		time.Sleep(10 * time.Second)
		return
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashInLog$")
	cmd.Env = append(os.Environ(), "F1PARTY_TEST_CRASH=1", "HOME="+dir, "XDG_CONFIG_HOME="+dir, "AppData="+dir)
	if cmd.Run() == nil {
		t.Fatal("it didn't crash")
	}
	logs, _ := filepath.Glob(filepath.Join(dir, "f1party", "logs", "*.log"))
	if len(logs) != 1 {
		t.Fatalf("logs: %v", logs)
	}
	if b, _ := os.ReadFile(logs[0]); !strings.Contains(string(b), "panic: test crash") {
		t.Errorf("the crash isn't in the log:\n%s", b)
	}
}
