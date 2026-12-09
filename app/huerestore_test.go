package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Seven or more lights that were off are back within the 3 seconds quit waits (their half-second waits
// overlap), and each light still gets "on" (with its old state) before "off".
func TestHueRestoreConcurrent(t *testing.T) {
	var mu sync.Mutex
	seq := map[string][]bool{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		parts := strings.Split(r.URL.Path, "/")
		id := parts[len(parts)-2]
		mu.Lock()
		seq[id] = append(seq[id], body["on"] == true)
		mu.Unlock()
		w.Write([]byte(`[{"success":{}}]`))
	}))
	defer server.Close()
	client := server.Client()
	transport := client.Transport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	client.Transport = transport
	old := hueHTTP
	hueHTTP = client
	defer func() { hueHTTP = old }()

	scene := &hueScene{settings: HueSettings{BridgeIP: "127.0.0.1", AppKey: "k"}, lights: map[string]map[string]any{}}
	const n = 10
	for i := range n {
		scene.lights[fmt.Sprint(i)] = map[string]any{"on": false, "bri": 100}
	}
	start := time.Now()
	if err := scene.restore(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 2500*time.Millisecond {
		t.Fatalf("restore took %v, quit waits at most 3 s", d)
	}
	for i := range n {
		if got := seq[fmt.Sprint(i)]; len(got) != 2 || !got[0] || got[1] {
			t.Errorf("light %d: requests on=%v, want [true false]", i, got)
		}
	}
}
