package main

// People: friends and teams through the relay. Every 30 s (and right after the party changes) the app tells the
// relay who it is (its fixed id plus a secret only this app knows), what it is doing, who its friends are and
// which teams it is in. The relay answers with what its mutual friends and teammates are doing, its teams and
// anything waiting for it: a new friend from a friend link, a party invite, a team invite, a removal from a team
// (the relay then lists that team's key as lost and the app drops it). Strangers never see
// what you watch.

import (
	cryptorand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// TeamRef: a team this app is in. The key proves membership; the name is what the relay last said.
type TeamRef struct {
	Key  string `json:"key"`
	Name string `json:"name,omitempty"`
}

// teams: this relay's team list (live, or the test relay's own: a test build never sends the live team keys).
func (c *config) teams() *[]TeamRef {
	if onTestRelay() {
		return &c.TeamsTest
	}
	return &c.Teams
}

// cfgTeams: this relay's teams from the saved config.
func cfgTeams() *[]TeamRef { c := loadConfig(); return c.teams() }

// teamID: the team's id is part of its key (f1p_<id8><secret24>).
func teamID(key string) string {
	if len(key) < len(groupKeyPrefix)+8 {
		return ""
	}
	return key[len(groupKeyPrefix) : len(groupKeyPrefix)+8]
}

// inviteTargets: where "Invite" sent the party last time; the Stream Deck key and planned parties reuse it.
type inviteTargets struct {
	Teams   []string `json:"teams,omitempty"` // team ids
	Friends []string `json:"friends,omitempty"`
	Own     bool     `json:"own,omitempty"` // the own Discord webhook
}

// PersonStatus: what someone is doing right now (nil when idle or offline).
type PersonStatus struct {
	Mode  string `json:"mode"` // host | guest
	Code  string `json:"code"`
	Title string `json:"title,omitempty"`
	Live  bool   `json:"live,omitempty"`
}

type Person struct {
	ID     string        `json:"id"`
	Name   string        `json:"name"`
	Seen   int64         `json:"seen"` // unix ms, last time their app checked in
	Status *PersonStatus `json:"status"`
	Friend bool          `json:"friend"`
	Teams  []string      `json:"teams"`
	Pic    string        `json:"pic,omitempty"`   // version of their profile picture (none: the letter)
	Asked  bool          `json:"asked,omitempty"` // we sent them a friend request (a teammate, not answered yet)
}

// PeopleNews: a short message the window shows once as a pop-up.
type PeopleNews struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	At   int64  `json:"at"`
}

func addPeopleNews(text string) {
	now := time.Now().UnixMilli()
	peopleNow.mu.Lock()
	peopleNow.news = append(slices.DeleteFunc(peopleNow.news, func(n PeopleNews) bool { return now-n.At > 120_000 }),
		PeopleNews{ID: fmt.Sprint(now, len(peopleNow.news)), Text: text, At: now})
	peopleNow.mu.Unlock()
}

// FriendRequest: a teammate asked to be friends (kept by the relay until accepted or declined).
type FriendRequest struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Pic  string `json:"pic,omitempty"`
	At   int64  `json:"at"`
}

type TeamInfo struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Owner   bool   `json:"owner"`             // this app is the team's moderator (started it)
	OwnerID string `json:"ownerId,omitempty"` // who the moderator is
	Members int    `json:"members"`
	Logo    string `json:"logo,omitempty"` // version of the team's logo
	Key     string `json:"key,omitempty"`  // the team's current key (new after the owner removed someone)
}

// PartyInvite: someone invited this app to their party (in the app, not through Discord).
type PartyInvite struct {
	From  string `json:"from"`
	Name  string `json:"name"`
	Code  string `json:"code"`
	Title string `json:"title,omitempty"`
	At    int64  `json:"at"`
}

// TeamInvite: a friend invited this app to a team; accepting uses the one-time team link inside.
type TeamInvite struct {
	Token string `json:"token"`
	Team  string `json:"team"`
	Name  string `json:"name"`
	At    int64  `json:"at"`
}

type peopleState struct {
	mu          sync.Mutex
	people      []Person
	teams       []TeamInfo
	invites     []PartyInvite
	teamInvites []TeamInvite
	requests    []FriendRequest
	requestSeen map[string]bool // requests already shown as a notification
	news        []PeopleNews    // short messages for the window (someone accepted, unfriended, removed you)
	online      bool            // the last check-in worked
	checked     int64           // unix ms of the last answer
	plans       []SharedPlan    // planned parties: yours and your friends' and teammates', with the answers (#24)
	poke        chan struct{}
}

// SharedPlan: a planned party as the relay shows it to its invited (the planner's friends and teammates).
type SharedPlan struct {
	ID        string       `json:"id"`
	Owner     string       `json:"owner"`
	OwnerName string       `json:"ownerName"`
	Mine      bool         `json:"mine,omitempty"`
	Title     string       `json:"title"`
	At        int64        `json:"at"`
	Code      string       `json:"code"`
	Replay    bool         `json:"replay,omitempty"`
	Session   int          `json:"session"`
	RSVP      []PlanAnswer `json:"rsvp"`
}

type PlanAnswer struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	A    string `json:"a"` // going | maybe | no
	Me   bool   `json:"me,omitempty"`
}

// planAnswer: answer a planned party ("" takes it back), then check in so everyone's list is right.
func (p *Party) planAnswer(owner, plan, answer string) error {
	var ok struct{ OK bool }
	if err := relayJSON("/plan/rsvp", with(me(), "owner", owner, "plan", plan, "answer", answer), &ok); err != nil {
		return err
	}
	p.checkPeople()
	return nil
}

// sharedPlans: a copy of the planned parties for the calendar.
func sharedPlans() []SharedPlan {
	peopleNow.mu.Lock()
	defer peopleNow.mu.Unlock()
	return slices.Clone(peopleNow.plans)
}

var peopleNow = &peopleState{poke: make(chan struct{}, 1)}

// pokePeople: check in now instead of at the next 30 s tick (after joining, leaving, a new team...).
func pokePeople() {
	select {
	case peopleNow.poke <- struct{}{}:
	default:
	}
}

// presenceSecret: made once and kept in the settings; it proves to the relay that this app owns its id.
func presenceSecret() string {
	var s string
	updateConfig(func(c *config) {
		sec := &c.Secret
		if onTestRelay() {
			sec = &c.SecretTest // the live secret never goes to the test relay
		}
		if len(*sec) < 20 {
			var b [18]byte
			_, _ = cryptorand.Read(b[:])
			*sec = hex.EncodeToString(b[:])
		}
		s = *sec
	})
	return s
}

// me: the fields every signed-in relay call carries.
func me() map[string]any {
	return map[string]any{"id": persistentID(), "secret": presenceSecret(), "name": cleanName(loadConfig().Name)}
}

func with(m map[string]any, kv ...any) map[string]any {
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return m
}

// migrateTeams: a team key kept as the Discord setting (1.1.0 to 1.3.0) moves to the team list.
func migrateTeams() {
	updateConfig(func(c *config) {
		if isGroupKey(c.Webhook) {
			if !slices.ContainsFunc(c.Teams, func(t TeamRef) bool { return t.Key == c.Webhook }) {
				c.Teams = append(c.Teams, TeamRef{Key: c.Webhook, Name: c.TeamName}) // old setting: a live team
			}
			c.Webhook, c.TeamName = "", ""
		}
	})
}

func addTeam(key, name string) {
	updateConfig(func(c *config) {
		for i := range *c.teams() {
			if (*c.teams())[i].Key == key {
				(*c.teams())[i].Name = name
				return
			}
		}
		*c.teams() = append(*c.teams(), TeamRef{Key: key, Name: name})
	})
	pokePeople()
}

func teamKeyByID(id string) string {
	for _, t := range *cfgTeams() {
		if teamID(t.Key) == id {
			return t.Key
		}
	}
	return ""
}

// myStatus: what this app reports: the party it's in and what it shows.
func myStatus(p *Party) map[string]any {
	s := p.Snapshot()
	if s.Mode == "idle" || s.Code == "" {
		return nil
	}
	st := map[string]any{"mode": s.Mode, "code": s.Code}
	if s.Feed != nil {
		st["title"], st["live"] = s.Feed.Title, s.Feed.Live
	}
	return st
}

// watchPeople: the check-in loop. Runs for the whole life of the app.
func (p *Party) watchPeople() {
	last := ""
	tick := time.NewTicker(30 * time.Second)
	statusTick := time.NewTicker(3 * time.Second)
	check := p.checkPeople
	check()
	for {
		select {
		case <-tick.C:
		case <-peopleNow.poke:
		case <-statusTick.C:
			// what we show changed (joined, left, another session): tell friends now, not in 30 s
			s := myStatus(p)
			key := ""
			if s != nil {
				key = s["code"].(string) + "|" + anyString(s["title"]) + "|" + s["mode"].(string)
			}
			if key == last {
				continue
			}
			last = key
		}
		check()
	}
}

// checkPeople: one check-in with the relay (see watchPeople).
func (p *Party) checkPeople() {
	c := loadConfig()
	var friends, teams []string
	for _, f := range c.Friends {
		friends = append(friends, f.ID)
	}
	for _, t := range *c.teams() {
		teams = append(teams, t.Key)
	}
	plans := []map[string]any{} // never null: an empty list cancels plans on the relay
	for _, pl := range c.Plans {
		plans = append(plans, map[string]any{"id": pl.ID, "title": pl.Title, "at": pl.At, "code": pl.Code, "replay": pl.Replay, "session": pl.Session})
	}
	var r struct {
		Plans    []SharedPlan
		People   []Person
		Teams    []TeamInfo
		Inbox    []map[string]any
		Requests []FriendRequest
		Lost     []string
		Me       *struct{ Pic string } // a relay with pictures: which one it has of you
	}
	err := relayJSON("/people", with(me(), "status", myStatus(p), "friends", friends, "teams", teams, "plans", plans), &r)
	peopleNow.mu.Lock()
	peopleNow.online = err == nil
	var newReqs []FriendRequest
	if err == nil {
		peopleNow.people, peopleNow.teams, peopleNow.checked = r.People, r.Teams, time.Now().UnixMilli()
		peopleNow.plans = r.Plans
		peopleNow.requests = slices.DeleteFunc(r.Requests, func(q FriendRequest) bool { return isFriend(c.Friends, q.ID) })
		if peopleNow.requestSeen == nil {
			peopleNow.requestSeen = map[string]bool{}
		}
		for _, q := range peopleNow.requests {
			if !peopleNow.requestSeen[q.ID] {
				peopleNow.requestSeen[q.ID] = true
				newReqs = append(newReqs, q)
			}
		}
	}
	peopleNow.mu.Unlock()
	for _, q := range newReqs {
		if sendNotification != nil {
			_ = sendNotification(q.Name+" wants to be friends", "Open F1 Party: Friends, the inbox button, Accept.")
		}
	}
	if err != nil {
		return
	}
	// names the relay knows (renamed teams) and keys that stopped working
	updateConfig(func(c *config) {
		*c.teams() = slices.DeleteFunc(*c.teams(), func(t TeamRef) bool { return slices.Contains(r.Lost, t.Key) })
		for i := range *c.teams() {
			for _, ti := range r.Teams {
				if ti.ID == teamID((*c.teams())[i].Key) {
					(*c.teams())[i].Name = ti.Name
					if ti.Key != "" && ti.Key != (*c.teams())[i].Key && teamID(ti.Key) == ti.ID {
						(*c.teams())[i].Key = ti.Key // someone was removed from the team: it has a new key
					}
				}
			}
		}
	})
	for _, ev := range r.Inbox {
		p.handleInbox(ev)
	}
	if r.Me != nil {
		syncMyPic(&r.Me.Pic)
	}
	markPeopleChanged()
}

func anyString(v any) string {
	s, _ := v.(string)
	return s
}

func (p *Party) handleInbox(ev map[string]any) {
	str := func(k string) string { return anyString(ev[k]) }
	at := int64(0)
	if f, ok := ev["at"].(float64); ok {
		at = int64(f)
	}
	switch str("type") {
	case "friend": // someone used our friend link: friends on both sides
		if id, name := str("id"), str("name"); id != "" {
			addFriend(id, name)
			p.SetNote("You and " + name + " are friends now")
			if ev["accepted"] == true {
				addPeopleNews(name + " accepted your friend request")
			} else {
				addPeopleNews(name + " used your friend link: you're friends now")
			}
			if sendNotification != nil {
				how := "They used your friend link in F1 Party."
				if ev["accepted"] == true {
					how = "They accepted your friend request."
				}
				_ = sendNotification(name+" is your friend now", how)
			}
		}
	case "party":
		inv := PartyInvite{From: str("from"), Name: str("name"), Code: str("code"), Title: str("title"), At: at}
		peopleNow.mu.Lock()
		peopleNow.invites = append(slices.DeleteFunc(peopleNow.invites, func(i PartyInvite) bool { return i.From == inv.From }), inv)
		peopleNow.mu.Unlock()
		if sendNotification != nil {
			what := "their F1 Party"
			if inv.Title != "" {
				what = inv.Title
			}
			_ = sendNotification(inv.Name+" invites you", "Join "+what+": open F1 Party and click Join.")
		}
	case "team":
		inv := TeamInvite{Token: str("token"), Team: str("team"), Name: str("name"), At: at}
		peopleNow.mu.Lock()
		peopleNow.teamInvites = append(peopleNow.teamInvites, inv)
		peopleNow.mu.Unlock()
		if sendNotification != nil {
			_ = sendNotification(inv.Name+" invites you to team "+inv.Team, "Open F1 Party and click Accept under Teams.")
		}
	case "unfriend": // they removed us as a friend: gone here too
		if id := str("id"); id != "" && isFriend(loadConfig().Friends, id) {
			RemoveFriend(id)
			p.SetNote(str("name") + " is no longer your friend")
			addPeopleNews(str("name") + " is no longer your friend")
		}
	case "kicked": // the team's owner removed us; the next check-in drops the key (see Lost)
		p.SetNote(str("name") + " removed you from team " + str("team"))
		addPeopleNews(str("name") + " removed you from team " + str("team"))
		pokePeople()
	}
}

// peopleReq: the fields the Friends and Teams tabs' actions send (each uses a few).
type peopleReq struct {
	ID, Name, Webhook, To, Token, From, Link, Pic string
	Teams, Friends                                []string
	Own                                           bool
}

// PeopleView: what the Friends and Teams tabs show.
type PeopleView struct {
	Online      bool            `json:"online"`
	Friends     []FriendView    `json:"friends"`
	Teams       []TeamView      `json:"teams"`
	Invites     []PartyInvite   `json:"invites"`
	TeamInvites []TeamInvite    `json:"teamInvites"`
	Requests    []FriendRequest `json:"requests"` // teammates who asked to be friends
	News        []PeopleNews    `json:"news"`
	OwnWebhook  bool            `json:"ownWebhook"`
}

type FriendView struct {
	Friend
	Mutual bool          `json:"mutual"` // the relay knows them as a friend both ways
	Pic    string        `json:"pic,omitempty"`
	Status *PersonStatus `json:"status"`
	Online bool          `json:"online"`
}

type TeamView struct {
	TeamInfo
	People []Person `json:"people"`
}

func peopleView() PeopleView {
	c := loadConfig()
	peopleNow.mu.Lock()
	defer peopleNow.mu.Unlock()
	now := time.Now().UnixMilli()
	byID := map[string]Person{}
	for _, x := range peopleNow.people {
		byID[x.ID] = x
	}
	// empty lists, never null: the window walks them
	v := PeopleView{Online: peopleNow.online, OwnWebhook: validWebhook(c.Webhook), Friends: []FriendView{}, Teams: []TeamView{},
		Invites: []PartyInvite{}, TeamInvites: []TeamInvite{}, Requests: []FriendRequest{}, News: []PeopleNews{}}
	for _, f := range c.Friends {
		fv := FriendView{Friend: f}
		if x, ok := byID[f.ID]; ok {
			fv.Mutual, fv.Status, fv.Online, fv.Pic = x.Friend, x.Status, now-x.Seen < 90_000, x.Pic
		}
		v.Friends = append(v.Friends, fv)
	}
	for _, t := range *c.teams() {
		tv := TeamView{TeamInfo: TeamInfo{ID: teamID(t.Key), Name: t.Name, Members: 1}, People: []Person{}}
		for _, ti := range peopleNow.teams {
			if ti.ID == tv.ID {
				tv.TeamInfo = ti
			}
		}
		for _, x := range peopleNow.people {
			if slices.Contains(x.Teams, tv.ID) {
				tv.People = append(tv.People, x)
			}
		}
		v.Teams = append(v.Teams, tv)
	}
	// party invites stay for two hours
	peopleNow.invites = slices.DeleteFunc(peopleNow.invites, func(i PartyInvite) bool { return now-i.At > 2*3600_000 })
	v.Invites = append(v.Invites, peopleNow.invites...)
	v.TeamInvites = append(v.TeamInvites, peopleNow.teamInvites...)
	v.Requests = append(v.Requests, peopleNow.requests...)
	v.News = append(v.News, peopleNow.news...)
	return v
}

// Friend requests between teammates (outside a party; in a party the party messages carry them, friends.go).
func friendRelay(path, to string, out any) error {
	err := relayJSON(path, with(me(), "to", to), out)
	if err != nil && (strings.Contains(err.Error(), "Not found") || strings.Contains(err.Error(), "404")) {
		return errors.New("friend requests work once the F1 Party relay has been updated")
	}
	return err
}

// unfriendOnRelay: tell the relay, so the other app drops you as well (an old relay can't: then only here).
func unfriendOnRelay(id string) {
	var out any
	_ = friendRelay("/friend/remove", id, &out)
}

// friendAnswer: what a friend request led to.
type friendAnswer struct {
	Friends bool   `json:"friends"`           // you're friends now
	Already bool   `json:"already,omitempty"` // you already were
	Name    string `json:"name,omitempty"`
}

// askTeammate: send a teammate a friend request (or accept theirs, when they asked first).
func askTeammate(id string) (friendAnswer, error) {
	var out friendAnswer
	if err := friendRelay("/friend/ask", id, &out); err != nil {
		return out, err
	}
	if out.Friends {
		addFriend(id, personName(id))
	}
	if out.Name == "" {
		out.Name = personName(id)
	}
	pokePeople()
	return out, nil
}

// answerFriendRequest: accept (friends on both sides) or decline a teammate's request.
func answerFriendRequest(id string, accept bool) (friendAnswer, error) {
	name := personName(id)
	peopleNow.mu.Lock()
	peopleNow.requests = slices.DeleteFunc(peopleNow.requests, func(q FriendRequest) bool { return q.ID == id })
	peopleNow.mu.Unlock()
	if !accept {
		var out any
		err := friendRelay("/friend/decline", id, &out)
		pokePeople()
		return friendAnswer{}, err
	}
	var out friendAnswer
	if err := friendRelay("/friend/accept", id, &out); err != nil {
		pokePeople()
		return out, err
	}
	if out.Name == "" {
		out.Name = name
	}
	addFriend(id, out.Name)
	pokePeople()
	return out, nil
}

// personName: the name the relay last gave for someone (requests, teammates).
func personName(id string) string {
	peopleNow.mu.Lock()
	defer peopleNow.mu.Unlock()
	for _, q := range peopleNow.requests {
		if q.ID == id {
			return q.Name
		}
	}
	for _, x := range peopleNow.people {
		if x.ID == id {
			return x.Name
		}
	}
	return "A friend"
}

func dismissInvite(from string) {
	peopleNow.mu.Lock()
	peopleNow.invites = slices.DeleteFunc(peopleNow.invites, func(i PartyInvite) bool { return i.From == from })
	peopleNow.mu.Unlock()
}

func dropTeamInvite(token string) {
	peopleNow.mu.Lock()
	peopleNow.teamInvites = slices.DeleteFunc(peopleNow.teamInvites, func(i TeamInvite) bool { return i.Token == token })
	peopleNow.mu.Unlock()
}

// newFriendLink: a link that makes whoever opens it your friend (and gets them F1 Party).
func newFriendLink() (string, error) {
	var r struct{ URL string }
	if err := relayJSON("/friend/link", me(), &r); err != nil {
		return "", err
	}
	return r.URL, nil
}

// redeemFriendLink: someone's friend link was opened here: friends on both sides.
func redeemFriendLink(token string) (string, error) {
	var r struct{ ID, Name string }
	if err := relayJSON("/friend/redeem", with(me(), "token", token), &r); err != nil {
		return "", err
	}
	addFriend(r.ID, r.Name)
	pokePeople()
	return r.Name, nil
}

// friendLinkToken: the token in a friend link (https://…/f1party/friend/TOKEN or f1party://friend/TOKEN), or "".
func friendLinkToken(s string) string {
	if rest, ok := strings.CutPrefix(s, "f1party://friend/"); ok {
		return groupToken("f1party://group/" + rest)
	}
	rest, ok := strings.CutPrefix(s, "https://")
	if !ok {
		rest, ok = strings.CutPrefix(s, "http://")
	}
	if ok {
		for _, p := range []string{"/f1party/friend/", "/f1party-test/friend/"} { // the live or the test relay
			if i := strings.Index(rest, p); i > 0 && !strings.ContainsAny(rest[:i], "/?#") {
				return groupToken("f1party://group/" + rest[i+len(p):])
			}
		}
	}
	return ""
}

// joinTeamByKey: a pasted team key; the relay says which team it is.
func joinTeamByKey(key string) error {
	var r struct{ Name string }
	if err := relayJSON("/team/info", map[string]string{"key": key}, &r); err != nil {
		return err
	}
	addTeam(key, r.Name)
	return nil
}

func teamCall(path, id string, extra ...any) error {
	key := teamKeyByID(id)
	if key == "" {
		return errors.New("you're not in that team")
	}
	var out any
	err := relayJSON(path, with(me(), append([]any{"key", key}, extra...)...), &out)
	pokePeople()
	return err
}

func leaveTeam(id string) error {
	key := teamKeyByID(id)
	err := teamCall("/team/leave", id)
	gone := err != nil && strings.Contains(err.Error(), "Unknown team key") // the team is gone anyway
	if err != nil && !gone {
		return err // not reached: the key stays, so leaving can be tried again
	}
	updateConfig(func(c *config) {
		*c.teams() = slices.DeleteFunc(*c.teams(), func(t TeamRef) bool { return t.Key == key })
	})
	return nil
}

func teamLink(id string) (string, error) {
	key := teamKeyByID(id)
	if key == "" {
		return "", errors.New("you're not in that team")
	}
	var r struct{ URL string }
	if err := relayJSON("/group/invite", map[string]string{"key": key}, &r); err != nil {
		return "", err
	}
	return r.URL, nil
}

// sendPartyInvites: the party code to Discord (teams, own webhook) and to friends in their app.
func sendPartyInvites(t inviteTargets, name, code, watching string) (int, error) {
	c := loadConfig()
	var errs []string
	sent := 0
	for _, id := range t.Teams {
		key := teamKeyByID(id)
		if key == "" {
			continue
		}
		if err := sendInvite(key, name, code, watching); err != nil {
			errs = append(errs, err.Error())
		} else {
			sent++
		}
	}
	if t.Own && validWebhook(c.Webhook) {
		if err := sendInvite(c.Webhook, name, code, watching); err != nil {
			errs = append(errs, err.Error())
		} else {
			sent++
		}
	}
	if len(t.Friends) > 0 {
		var r struct{ Sent int }
		if err := relayJSON("/invite/send", with(me(), "to", t.Friends, "code", code, "title", watching), &r); err != nil {
			errs = append(errs, err.Error())
		} else {
			sent += r.Sent
		}
	}
	if len(errs) > 0 {
		return sent, errors.New(strings.Join(errs, " · "))
	}
	return sent, nil
}

// defaultTargets: the last choice, else every team and the own webhook.
func defaultTargets() inviteTargets {
	c := loadConfig()
	if c.InviteTo != nil {
		return *c.InviteTo
	}
	var t inviteTargets
	for _, tr := range *c.teams() {
		t.Teams = append(t.Teams, teamID(tr.Key))
	}
	t.Own = validWebhook(c.Webhook)
	return t
}

// discordDests: every Discord destination (teams and the own webhook), for planned parties.
func discordDests() []string {
	c := loadConfig()
	var d []string
	for _, t := range *c.teams() {
		d = append(d, t.Key)
	}
	if validWebhook(c.Webhook) {
		d = append(d, c.Webhook)
	}
	return d
}

// toAllDests runs f for every Discord destination; an error only when none of them worked.
func toAllDests(f func(dest string) error) error {
	var last error
	ok := false
	for _, d := range discordDests() {
		if err := f(d); err != nil {
			last = err
		} else {
			ok = true
		}
	}
	if ok {
		return nil
	}
	return last
}
