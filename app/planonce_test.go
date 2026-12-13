package main

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type countPosts struct{ n atomic.Int32 }

func (c *countPosts) RoundTrip(*http.Request) (*http.Response, error) {
	c.n.Add(1)
	time.Sleep(50 * time.Millisecond) // Discord takes a moment: the second request comes in meanwhile
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}")), Header: http.Header{}}, nil
}

// Two requests to plan the same session at once post the announcement once, and keep one plan.
func TestPlanAnnouncedOnce(t *testing.T) {
	testConfig(t)
	updateConfig(func(c *config) { c.Webhook = "https://discord.com/api/webhooks/123456789/abcdefghijkl" })
	posts := &countPosts{}
	old := discordHTTP.Transport
	discordHTTP.Transport = posts
	defer func() { discordHTTP.Transport = old }()
	calendar.Lock()
	oldS, oldM := calendar.sessions, calendar.meetings
	start := time.Now().Add(48 * time.Hour)
	calendar.sessions = []CalSession{{Key: 9001, Meeting: 77, Type: "Race", Name: "Race", Start: start, End: start.Add(2 * time.Hour)}}
	calendar.meetings = map[int]CalMeeting{77: {Key: 77, Name: "Test Grand Prix"}}
	calendar.Unlock()
	defer func() { calendar.Lock(); calendar.sessions, calendar.meetings = oldS, oldM; calendar.Unlock() }()

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := Plan(9001, 0, "Jeremy", "ABCD"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := posts.n.Load(); n != 1 {
		t.Fatalf("announced %d times, want 1", n)
	}
	if ps := loadConfig().Plans; len(ps) != 1 || !ps[0].Announced {
		t.Fatalf("plans: %+v", ps)
	}
	// the scheduler finds nothing left to post
	pl := loadConfig().Plans[0]
	announceLater(pl.ID, pl.At, "Jeremy")
	if n := posts.n.Load(); n != 1 {
		t.Fatalf("announced again by the scheduler: %d", n)
	}
}
