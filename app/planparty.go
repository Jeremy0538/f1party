package main

// Planning inside a party. Only the host plans: a plan made while hosting keeps the party's code, so when it
// starts the party (its guests too) switches to the session. The host tells the guests what is planned (the
// state's Plans). A guest can propose a session: the proposal rides on the guest's status ("q…" in the request
// slot) and the host plans it or turns it down; the state's PlanDone tells the guest it was answered.

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"log"
	"strings"
	"time"
)

// PartyPlan: a planned session as the host shows it to the party.
type PartyPlan struct {
	Session int    `json:"session"`
	Title   string `json:"title"`
	At      int64  `json:"at"` // unix seconds
	Replay  bool   `json:"replay,omitempty"`
}

// Proposal (host): a guest proposes a session for the party.
type Proposal struct {
	Key     string `json:"key"` // member id + "." + their request number
	Name    string `json:"name"`
	Session int    `json:"session"`
	Title   string `json:"title"`
	At      int64  `json:"at"` // when the party would start (unix seconds)
	Replay  bool   `json:"replay,omitempty"`
}

// hostPlans: everything the host planned, the soonest first (at most 8). Also plans made before this party:
// when one starts while hosting, this party switches to it (startPlan), so its guests see them all. A
// cancelled plan is gone from the config, so it is gone for the guests too.
func hostPlans() []PartyPlan {
	var out []PartyPlan
	for _, pl := range loadConfig().Plans {
		out = append(out, PartyPlan{Session: pl.Session, Title: pl.Title, At: pl.At, Replay: pl.Replay})
	}
	slices.SortFunc(out, func(a, b PartyPlan) int { return int(a.At - b.At) })
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}

// Propose (guest): ask the host to plan this session (at as for Plan: 0 = live at its start).
func (p *Party) Propose(key int, at int64) error {
	s, _, ok := calSession(key)
	if !ok {
		return errors.New("unknown session")
	}
	start, replay, err := planWhen(s, at)
	if err != nil {
		return err
	}
	if !replay {
		at = 0 // live: at the session's start (sent as 0)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.st.Mode != "guest" {
		return errors.New("only a guest proposes; plan it yourself")
	}
	p.reqN++
	p.req = fmt.Sprintf("q%d.%d.%s", p.reqN, key, strconv.FormatInt(at, 36))
	p.proposed = &PartyPlan{Session: key, At: start, Replay: replay}
	return nil
}

// parseProposal: "q3.9876.t5abc1" → request number, session and time (0: live, at the session's start).
func parseProposal(r string) (n string, session int, at int64, ok bool) {
	parts := strings.Split(strings.TrimPrefix(r, "q"), ".")
	if !strings.HasPrefix(r, "q") || len(parts) != 3 || len(parts[0]) > 6 {
		return "", 0, 0, false
	}
	k, err1 := strconv.Atoi(parts[1])
	t, err2 := strconv.ParseInt(parts[2], 36, 64)
	if err1 != nil || err2 != nil || k <= 0 || t < 0 {
		return "", 0, 0, false
	}
	return parts[0], k, t, true
}

// hostProposals (host): the guests' open proposals, from their statuses. Answered ones are left out; one
// that can't be planned anymore (its time has passed) too.
func (p *Party) hostProposals() {
	p.mu.Lock()
	members := append([]Member(nil), p.st.Members...)
	done := p.planDone
	p.mu.Unlock()
	var out []Proposal
	for _, m := range members {
		if m.Role != "guest" || m.ID == "" {
			continue
		}
		n, key, at, ok := parseProposal(m.Req)
		if !ok || slices.Contains(done, m.ID+"."+n) {
			continue
		}
		s, mt, ok := calSession(key)
		if !ok {
			continue
		}
		at, replay, err := planWhen(s, at)
		if err != nil {
			continue
		}
		out = append(out, Proposal{Key: m.ID + "." + n, Name: m.Name, Session: key, Title: sessionTitle(s, mt), At: at, Replay: replay})
	}
	p.set(func(s *Status) { s.Proposals = out })
	// a new proposal: a notification, so the host sees it also with the window closed
	for _, x := range out {
		p.mu.Lock()
		seen := p.propSeen[x.Key]
		if p.propSeen != nil {
			p.propSeen[x.Key] = true
		}
		p.mu.Unlock()
		if !seen && sendNotification != nil {
			what := "live"
			if x.Replay {
				what = "replay " + time.Unix(x.At, 0).Format("Mon 15:04")
			}
			go sendNotification(x.Name+" proposes "+x.Title, "For your party ("+what+"). Plan it or turn it down in the calendar.")
		}
	}
}

// proposalsPlanned (host): this session is planned now (from the calendar's own Plan): the guests'
// proposals for it count as planned, so whoever proposed it is going.
func (p *Party) proposalsPlanned(session int) {
	s := p.Snapshot()
	p.mu.Lock()
	for _, x := range s.Proposals {
		if x.Session == session {
			p.planDone = append(p.planDone, x.Key)
		}
	}
	if len(p.planDone) > 20 {
		p.planDone = p.planDone[len(p.planDone)-20:]
	}
	p.mu.Unlock()
	p.hostProposals()
}

// AnswerProposal (host): plan a guest's proposal for this party, or turn it down.
func (p *Party) AnswerProposal(key string, accept bool) error {
	s := p.Snapshot()
	if s.Mode != "host" {
		return errors.New("only the host plans for the party")
	}
	i := slices.IndexFunc(s.Proposals, func(x Proposal) bool { return x.Key == key })
	if i < 0 {
		return errors.New("that proposal is gone")
	}
	if accept {
		at := s.Proposals[i].At
		if !s.Proposals[i].Replay {
			at = 0
		}
		if _, err := Plan(s.Proposals[i].Session, at, cleanName(loadConfig().Name), s.Code); err != nil {
			return err
		}
	}
	p.mu.Lock()
	p.planDone = append(p.planDone, key)
	if len(p.planDone) > 20 {
		p.planDone = p.planDone[len(p.planDone)-20:]
	}
	p.mu.Unlock()
	p.hostProposals()
	return nil
}

// guestPlans (guest): the host's plans and answers from its latest state; an answered proposal is dropped.
func (p *Party) guestPlans() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.host == nil {
		return
	}
	p.st.Plans = p.host.Plans
	if p.proposed != nil {
		if n, _, _, ok := parseProposal(p.req); ok && slices.Contains(p.host.PlanDone, p.id+"."+n) {
			// answered: planned (the host's plans have it) → you're going, without answering it yourself
			session := p.proposed.Session
			if slices.ContainsFunc(p.host.Plans, func(x PartyPlan) bool { return x.Session == session }) {
				hostID := ""
				for _, m := range p.st.Members {
					if m.Role == "host" {
						hostID = m.ID
					}
				}
				go p.goingToProposed(session, hostID)
			}
			p.proposed, p.req = nil, ""
		}
	}
	p.st.Proposed = p.proposed
}

// goingToProposed (guest): the host planned your proposal; answer "going" for you once the plan reaches
// you as a planned party of the host's (friends and teammates see those; it can take a moment).
func (p *Party) goingToProposed(session int, hostID string) {
	for i := range 60 { // the relay pokes us when the host's plans change; look every 2 s for 2 minutes
		if i%5 == 0 {
			pokePeople()
		}
		time.Sleep(2 * time.Second)
		for _, sp := range sharedPlans() {
			if sp.Session != session || sp.Mine || (hostID != "" && sp.Owner != hostID) {
				continue
			}
			if slices.ContainsFunc(sp.RSVP, func(a PlanAnswer) bool { return a.Me && a.A != "" }) {
				return // answered already
			}
			if err := p.planAnswer(sp.Owner, sp.ID, "going"); err != nil {
				log.Printf("going to the proposed party: %v", err)
				continue
			}
			return
		}
	}
}

// cleanPlans: what a host sent about its plans, checked like the rest of its state (cleanHostState).
func cleanPlans(fs *FeedState, clip func(string, int) string) {
	if len(fs.Plans) > 8 {
		fs.Plans = fs.Plans[:8]
	}
	ok := fs.Plans[:0]
	for _, x := range fs.Plans {
		if x.Session > 0 && x.At > 0 && x.At < 1<<40 {
			x.Title = clip(x.Title, 120)
			ok = append(ok, x)
		}
	}
	fs.Plans = ok
	if len(fs.PlanDone) > 20 {
		fs.PlanDone = fs.PlanDone[:20]
	}
	done := fs.PlanDone[:0]
	for _, d := range fs.PlanDone {
		if id, n, found := strings.Cut(d, "."); found && plainID(id, 24) && plainID(n, 6) {
			done = append(done, d)
		}
	}
	fs.PlanDone = done
}

// plansKey: a short text of the plans and answers, to notice a change and send it at once.
func plansKey(fs FeedState) string {
	return fmt.Sprint(fs.Plans, fs.PlanDone)
}
