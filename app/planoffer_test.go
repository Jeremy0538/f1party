package main

import "testing"

// A planned party's time: it is offered (not started), and Not now removes it without opening anything.
func TestPlanOfferNotNow(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	updateConfig(func(c *config) { c.Plans = []plan{{ID: "P1", Title: "Test GP · Race", At: 1}, {ID: "P2", Title: "Other", At: 2}} })
	pl := loadConfig().Plans[0]
	offerPlan(&pl)
	defer offerPlan(nil)
	if r := planReady(); r == nil || r.ID != "P1" {
		t.Fatalf("not offered: %+v", r)
	}
	p := &Party{}
	if err := p.AnswerPlan("P1", false); err != nil {
		t.Fatal(err)
	}
	if r := planReady(); r != nil {
		t.Fatalf("still offered after Not now: %+v", r)
	}
	if ps := loadConfig().Plans; len(ps) != 1 || ps[0].ID != "P2" {
		t.Fatalf("plans after Not now: %+v", ps)
	}
	if err := p.AnswerPlan("P1", false); err == nil {
		t.Fatal("answering a plan that is gone should fail")
	}
}
