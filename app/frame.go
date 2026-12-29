package main

// Live sync on the picture itself. MultiViewer's video player knows the real-world time of the frame it shows
// (the stream carries it: EXT-X-PROGRAM-DATE-TIME), the same on every computer for the same stream. MultiViewer
// keeps a live stream at a target latency measured on that same time. F1 Party reads both from the player's
// window through the debug port. Before (up to 1.22) live streams were compared on MultiViewer's timing clock,
// which often didn't move when the picture did: corrections were repeated on a gap that never changed (the race of
// 2026-12-06: target latency 44 -> 16 s and 42 -> 64 s, one second at a time). That clock is only the fallback now.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"sync"
	"time"
)

// playerFrame: what a player window shows at a moment.
type playerFrame struct {
	Now     float64 `json:"now"`     // this computer's clock (unix ms) when it was read
	Frame   float64 `json:"frame"`   // real-world time (unix ms) of the frame on screen, evened out between streams
	Rate    float64 `json:"rate"`    // how fast it moves (0: paused, seeking or loading)
	Latency float64 `json:"latency"` // MultiViewer's own latency for it (s)
	Offset  float64 `json:"offset"`  // this stream's fixed offset on top of the target latency in the settings (s)
	Base    float64 `json:"base"`    // that target latency (s)
	Error   string  `json:"error"`
}

// at: the frame's time at another moment on this computer's clock.
func (f playerFrame) at(ms float64) float64 { return f.Frame + (ms-f.Now)*f.Rate }

// findPlayer (JavaScript): the player object and MultiViewer's latency tracker, from the page's React props.
const findPlayer = `
const findPlayer = () => {
  let root;
  for (const el of [document.getElementById('root'), document.getElementById('app'), document.body, ...document.querySelectorAll('body > *')]) {
    const k = el && Object.keys(el).find(k => k.startsWith('__reactContainer$'));
    if (k) { root = el[k]; break; }
  }
  if (!root) return null;
  root = (root.stateNode && root.stateNode.current) || root;
  const out = {};
  const todo = [root];
  for (let n = 0; todo.length && n < 50000; n++) {
    const f = todo.pop();
    const p = f.memoizedProps;
    if (p && typeof p === 'object') {
      if (!out.player && p.playerInstanceRef && p.playerInstanceRef.current && p.playerInstanceRef.current.video) out.player = p.playerInstanceRef.current;
      if (!out.tracker && p.latencyTracker && p.latencyTracker.getLiveLatency) out.tracker = p.latencyTracker;
      if (out.player && out.tracker) return out;
    }
    if (f.sibling) todo.push(f.sibling);
    if (f.child) todo.push(f.child);
  }
  return out.player ? out : null;
};`

// readFrameJS: MultiViewer computes the frame's time the same way for its own latency.
const readFrameJS = `(async () => {` + findPlayer + `
  const found = findPlayer();
  if (!found || !found.tracker) return {error: 'no player'};
  const {player: {player, video}, tracker} = found;
  if (!player.isDynamic()) return {error: 'not live'};
  const config = await window.f1mv.config.get();
  const now = Date.now();
  let frame;
  const m = player.getManifest && player.getManifest();
  const tl = m && m.presentationTimeline;
  const pdt = tl && tl.getProgramDateTimeForTime && tl.getProgramDateTimeForTime(video.currentTime);
  if (Number.isFinite(pdt)) frame = pdt * 1000;
  else { const d = player.getPlayheadTimeAsDate(); frame = d ? d.getTime() : NaN; }
  const latency = tracker.getLiveLatency();
  if (!Number.isFinite(frame) || !Number.isFinite(latency)) return {error: 'no frame time'};
  const base = config.baseTargetLatency || 30;
  const offset = (tracker.defaultTargetLatency || base) - base;
  const still = video.paused || video.seeking || video.readyState < 3;
  return {now, frame: frame + offset * 1000, rate: still ? 0 : video.playbackRate, latency, offset, base};
})()`

// setLatencyJS: the target latency in MultiViewer's settings (moves every live window along), and this player keeps
// itself at it again when a skip or pause had switched that off.
const setLatencyJS = `(async () => {` + findPlayer + `
  await window.f1mv.config.update({baseTargetLatency: %g});
  const found = findPlayer();
  if (found && found.tracker && !found.tracker.enabled && found.tracker.setEnabled) found.tracker.setEnabled(true);
  return true;
})()`

// playerPage: the window of this player. Several windows can show the session (onboards): the channel tells
// them apart; without a sure match none, rather than another stream's time.
func playerPage(pages []cdpPage, feed *Player) (cdpPage, bool) {
	if feed.StreamData == nil || feed.StreamData.ContentID == "" {
		return cdpPage{}, false
	}
	var same []cdpPage
	for _, p := range pages {
		_, route, ok := strings.Cut(p.URL, "#/player")
		if !ok {
			continue
		}
		route, _, _ = strings.Cut(route, "?")
		parts := strings.Split(strings.Trim(strings.TrimPrefix(route, "-v2"), "/"), "/")
		if parts[0] != feed.StreamData.ContentID {
			continue
		}
		if ch := feed.StreamData.ChannelID; ch != nil && len(parts) > 1 && parts[1] == fmt.Sprint(*ch) {
			return p, true
		}
		if len(parts) == 1 { // MultiViewer leaves the channel out for the main feed
			same = append(same, p)
		}
	}
	if len(same) == 1 && (feed.StreamData.ChannelID == nil || *feed.StreamData.ChannelID <= 0 || feed.StreamData.Title == "INTERNATIONAL") {
		return same[0], true
	}
	return cdpPage{}, false
}

// frameClock reads a player's frame about once a second and counts on in between.
type frameClock struct {
	mu     sync.Mutex
	last   playerFrame
	page   cdpPage
	player string // the player it was read from
	paused bool
	readAt time.Time
	failAt time.Time
	failed string
}

const (
	frameEvery = time.Second     // a fresh reading this often
	frameRetry = 5 * time.Second // after a failure
)

// read: the frame feed shows. ok is false when it can't be known (a replay, no debug port, another
// MultiViewer version); the caller then uses the timing clock.
func (c *frameClock) read(feed *Player) (playerFrame, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if feed == nil || feed.State == nil || !feed.State.Live {
		return playerFrame{}, false
	}
	if c.player != feed.ID {
		c.last, c.readAt, c.failAt, c.failed, c.player = playerFrame{}, time.Time{}, time.Time{}, "", feed.ID
	}
	if !c.readAt.IsZero() && c.paused == feed.State.Paused && time.Since(c.readAt) < frameEvery {
		return c.last, true
	}
	if !c.failAt.IsZero() && time.Since(c.failAt) < frameRetry {
		return playerFrame{}, false
	}
	f, page, err := readFrame(feed)
	if err != nil {
		if err.Error() != c.failed {
			log.Printf("live: can't read the picture's time (%v)", err)
		}
		c.failed, c.failAt, c.readAt = err.Error(), time.Now(), time.Time{}
		return playerFrame{}, false
	}
	if c.failed != "" || c.last.Now == 0 {
		log.Printf("live: in sync on the picture's own time (%.1f s behind real time, target %.1f s)", f.Latency, f.Base)
	}
	c.last, c.page, c.paused, c.readAt, c.failed, c.failAt = f, page, feed.State.Paused, time.Now(), "", time.Time{}
	return f, true
}

func readFrame(feed *Player) (playerFrame, cdpPage, error) {
	pages, err := cdpPages()
	if err != nil {
		return playerFrame{}, cdpPage{}, err
	}
	page, ok := playerPage(pages, feed)
	if !ok {
		return playerFrame{}, cdpPage{}, errors.New("player window not found")
	}
	v, err := cdpEval(page, readFrameJS, 1500*time.Millisecond)
	if err != nil {
		return playerFrame{}, cdpPage{}, err
	}
	var f playerFrame
	if err := json.Unmarshal(v, &f); err != nil {
		return playerFrame{}, cdpPage{}, err
	}
	if f.Error != "" {
		return playerFrame{}, cdpPage{}, errors.New(f.Error)
	}
	if f.Frame <= 0 || f.Now <= 0 || f.Base <= 0 {
		return playerFrame{}, cdpPage{}, errors.New("no frame time")
	}
	return f, page, nil
}

// follow puts this player gap seconds back (positive: it is ahead of the host). The new target is worked out
// from where the picture is now, not from the previous target, so doing it again gives the same answer: it can't
// run away. Returns the target it set and whether that is MultiViewer's limit.
func (c *frameClock) follow(gap float64) (set float64, limit bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.readAt.IsZero() {
		return 0, false, errors.New("no frame time")
	}
	set, limit = followTarget(c.last, gap)
	_, err = cdpEval(c.page, fmt.Sprintf(setLatencyJS, set), 3*time.Second)
	c.readAt = time.Time{}
	return set, limit, err
}

func followTarget(f playerFrame, gap float64) (set float64, limit bool) {
	want := f.Latency + gap - f.Offset
	set = math.Round(math.Max(minTargetLatency, math.Min(maxTargetLatency, want))*10) / 10
	return set, math.Abs(set-want) > 0.1
}

// liveFollow decides when to correct: at once after an event (joined, the host paused, played or skipped, Sync),
// else only a gap that stays. After a correction MultiViewer gets the time to move there.
type liveFollow struct {
	event    bool      // something happened: line up without waiting
	asked    bool      // Sync to host: also with auto-sync off
	offSince time.Time // the gap has been too big since
	setAt    time.Time // the last correction
	setGap   float64   // and the gap it was for
	tries    int       // corrections in a row that didn't help
}

const (
	frameTol    = 0.4              // s: close enough
	frameStays  = 3 * time.Second  // a gap has to last this long
	frameGiveUp = 2                // corrections that don't help, then wait for an event…
	frameAgain  = 2 * time.Minute  // …or this long
	frameTravel = 6 * time.Second  // MultiViewer needs a moment, plus about 10 s per second of gap (it plays 10 to 20% faster or slower)
	frameMost   = 60 * time.Second // and never longer than this
)

func (l *liveFollow) moved() { l.event, l.tries = true, 0 }

func (l *liveFollow) travelling(now time.Time) bool {
	if l.setAt.IsZero() {
		return false
	}
	t := frameTravel + time.Duration(math.Abs(l.setGap)*10*float64(time.Second))
	return now.Sub(l.setAt) < min(t, frameMost)
}

// due: correct now? gap in seconds, positive = ahead of the host.
func (l *liveFollow) due(now time.Time, gap float64) bool {
	ad := math.Abs(gap)
	if ad <= frameTol {
		*l = liveFollow{}
		return false
	}
	if l.travelling(now) {
		// on its way, unless the stream jumped away since (it loaded again, or the host moved)
		if ad < math.Abs(l.setGap)+2 || now.Sub(l.setAt) < frameTravel {
			return false
		}
		l.tries = 0
	} else if !l.setAt.IsZero() && l.setGap != 0 {
		if ad > math.Abs(l.setGap)/2 {
			l.tries++
		} else {
			l.tries = 0
		}
		l.setGap = 0 // counted
	}
	if l.tries >= frameGiveUp && !l.event && now.Sub(l.setAt) < frameAgain {
		return false
	}
	if l.offSince.IsZero() {
		l.offSince = now
	}
	return l.event || now.Sub(l.offSince) >= frameStays
}

func (l *liveFollow) did(now time.Time, gap float64) {
	l.event, l.asked, l.offSince, l.setAt, l.setGap = false, false, time.Time{}, now, gap
}
