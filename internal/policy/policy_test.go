package policy

import (
	"context"
	"testing"
	"time"

	"krushnet/internal/store"
)

func TestNormalizePattern(t *testing.T) {
	ok := map[string]string{
		"example.com":                         "example.com",
		"  Example.COM. ":                     "example.com",
		"*.example.com":                       "example.com",
		"https://www.YouTube.com/watch?v=abc": "www.youtube.com",
		"http://user@host.example.org:8080/x": "host.example.org",
		"localhost":                           "localhost",
	}
	for in, want := range ok {
		got, err := NormalizePattern(in)
		if err != nil || got != want {
			t.Errorf("NormalizePattern(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "   ", "*", "foo.*.com", "a..b", "has space.com"} {
		if got, err := NormalizePattern(bad); err == nil {
			t.Errorf("NormalizePattern(%q) = %q; want error", bad, got)
		}
	}
}

func at(day time.Weekday, hh, mm int) time.Time {
	// 2026-01-04 is a Sunday.
	return time.Date(2026, 1, 4+int(day), hh, mm, 0, 0, time.UTC)
}

func TestScheduleActive(t *testing.T) {
	weeknights := 1<<time.Sunday | 1<<time.Monday | 1<<time.Tuesday | 1<<time.Wednesday | 1<<time.Thursday
	overnight := store.Schedule{Days: weeknights, StartMin: 21 * 60, EndMin: 7 * 60}
	daytime := store.Schedule{Days: 1 << time.Saturday, StartMin: 9 * 60, EndMin: 17 * 60}
	allDay := store.Schedule{Days: 1 << time.Wednesday, StartMin: 0, EndMin: 0}

	cases := []struct {
		name string
		sc   store.Schedule
		t    time.Time
		want bool
	}{
		{"school night evening", overnight, at(time.Monday, 21, 0), true},
		{"before window", overnight, at(time.Monday, 20, 59), false},
		{"after midnight belongs to previous day", overnight, at(time.Tuesday, 6, 59), true},
		{"window ends at end time", overnight, at(time.Tuesday, 7, 0), false},
		{"Friday night not selected", overnight, at(time.Friday, 22, 0), false},
		{"Friday early morning from Thursday", overnight, at(time.Friday, 2, 0), true},
		{"Saturday early morning, Friday unselected", overnight, at(time.Saturday, 2, 0), false},
		{"Monday early morning from Sunday", overnight, at(time.Monday, 1, 0), true},
		{"daytime inside", daytime, at(time.Saturday, 12, 0), true},
		{"daytime wrong day", daytime, at(time.Sunday, 12, 0), false},
		{"daytime at end", daytime, at(time.Saturday, 17, 0), false},
		{"all day", allDay, at(time.Wednesday, 23, 59), true},
		{"all day other day", allDay, at(time.Thursday, 0, 0), false},
	}
	for _, c := range cases {
		if got := ScheduleActive(c.sc, c.t); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestScheduleDST(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("tzdata unavailable:", err)
	}
	sc := store.Schedule{Days: AllDays, StartMin: 21 * 60, EndMin: 22 * 60}
	// 2026-03-08 is the US spring-forward day; 21:30 local must still be inside.
	local := time.Date(2026, 3, 8, 21, 30, 0, 0, ny)
	if !ScheduleActive(sc, local.UTC().In(ny)) {
		t.Fatal("21:30 local on DST day should be inside 21:00-22:00")
	}
}

type fixture struct {
	t   *testing.T
	st  *store.Store
	eng *Engine
	ctx context.Context
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := store.OpenPath(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &fixture{t: t, st: st, eng: NewEngine(st, time.UTC), ctx: context.Background()}
}

func (f *fixture) rule(pattern, action, scope string, scopeID int64, sched *int64) int64 {
	f.t.Helper()
	r, err := f.st.CreateRule(f.ctx, store.Rule{Pattern: pattern, Action: action, Scope: scope, ScopeID: scopeID, ScheduleID: sched, Enabled: true})
	if err != nil {
		f.t.Fatal(err)
	}
	return r.ID
}

func (f *fixture) reload() {
	f.t.Helper()
	if err := f.eng.Reload(f.ctx); err != nil {
		f.t.Fatal(err)
	}
}

func TestEnginePrecedence(t *testing.T) {
	f := newFixture(t)
	kids, err := f.st.CreateGroup(f.ctx, store.Group{Name: "Kids"})
	if err != nil {
		t.Fatal(err)
	}
	kid := store.Device{ID: 10, GroupID: kids.ID}
	adult := store.Device{ID: 20, GroupID: 1}

	gBlock := f.rule("youtube.com", "block", "group", kids.ID, nil)
	f.rule("education.youtube.com", "allow", "group", kids.ID, nil)
	globalBlock := f.rule("badsite.example", "block", "global", 0, nil)
	f.rule("badsite.example", "allow", "device", adult.ID, nil)
	f.reload()
	now := at(time.Monday, 12, 0)

	check := func(name string, dev store.Device, q string, blocked bool, ruleID int64) {
		t.Helper()
		d := f.eng.Evaluate(dev, q, now)
		if d.Blocked != blocked || (ruleID != 0 && d.RuleID != ruleID) {
			t.Errorf("%s: got %+v, want blocked=%v rule=%d", name, d, blocked, ruleID)
		}
	}
	check("kid blocked on domain", kid, "youtube.com", true, gBlock)
	check("kid blocked on subdomain", kid, "m.youtube.com", true, gBlock)
	check("allow beats block in same scope", kid, "education.youtube.com", false, 0)
	check("suffix match is label based", kid, "notyoutube.com", false, 0)
	check("adult not affected by kids group", adult, "youtube.com", false, 0)
	check("global applies to kid", kid, "badsite.example", true, globalBlock)
	check("device allow beats global block", adult, "badsite.example", false, 0)
}

func TestEngineScheduleAndPause(t *testing.T) {
	f := newFixture(t)
	sc, err := f.st.CreateSchedule(f.ctx, store.Schedule{Name: "Bedtime", Days: AllDays, StartMin: 21 * 60, EndMin: 7 * 60})
	if err != nil {
		t.Fatal(err)
	}
	dev := store.Device{ID: 5, GroupID: 1}
	f.rule("games.example", "block", "device", dev.ID, &sc.ID)
	f.reload()

	if d := f.eng.Evaluate(dev, "games.example", at(time.Monday, 12, 0)); d.Blocked {
		t.Errorf("noon should be outside the schedule: %+v", d)
	}
	if d := f.eng.Evaluate(dev, "games.example", at(time.Monday, 22, 0)); !d.Blocked {
		t.Errorf("22:00 should be inside the schedule: %+v", d)
	}

	now := at(time.Monday, 12, 0)
	dev.PausedUntil = now.Add(time.Hour).Unix()
	if d := f.eng.Evaluate(dev, "anything.example", now); !d.Blocked || d.Reason != ReasonPaused {
		t.Errorf("paused device should be blocked: %+v", d)
	}
	dev.PausedUntil = now.Add(-time.Second).Unix()
	if d := f.eng.Evaluate(dev, "anything.example", now); d.Blocked {
		t.Errorf("expired pause should not block: %+v", d)
	}

	// Deleting the schedule deletes its rules.
	if err := f.st.DeleteSchedule(f.ctx, sc.ID); err != nil {
		t.Fatal(err)
	}
	f.reload()
	if d := f.eng.Evaluate(dev, "games.example", at(time.Monday, 22, 0)); d.Blocked {
		t.Errorf("rule should be gone with its schedule: %+v", d)
	}
}

func TestEngineGuard(t *testing.T) {
	f := newFixture(t)
	dev := store.Device{ID: 1, GroupID: 1}
	f.reload()
	now := at(time.Monday, 12, 0)
	d := f.eng.Evaluate(dev, "mozilla.cloudflare-dns.com", now)
	if !d.Blocked || d.Reason != ReasonGuard || !d.NXDomain {
		t.Errorf("guard should block DoH subdomain with NXDOMAIN: %+v", d)
	}
	if d := f.eng.Evaluate(dev, "use-application-dns.net", now); !d.Blocked {
		t.Errorf("Firefox canary should be blocked: %+v", d)
	}

	f.rule("dns.google", "allow", "device", dev.ID, nil)
	f.reload()
	if d := f.eng.Evaluate(dev, "dns.google", now); d.Blocked {
		t.Errorf("device allow should override guard: %+v", d)
	}

	if err := f.st.SetSetting(f.ctx, SettingBypassGuard, "0"); err != nil {
		t.Fatal(err)
	}
	f.reload()
	if d := f.eng.Evaluate(dev, "use-application-dns.net", now); d.Blocked {
		t.Errorf("guard disabled should not block: %+v", d)
	}
}

func TestDisabledRuleIgnored(t *testing.T) {
	f := newFixture(t)
	r, err := f.st.CreateRule(f.ctx, store.Rule{Pattern: "x.example", Action: "block", Scope: "global", Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	_ = r
	f.reload()
	if d := f.eng.Evaluate(store.Device{ID: 1, GroupID: 1}, "x.example", at(time.Monday, 12, 0)); d.Blocked {
		t.Errorf("disabled rule should not block: %+v", d)
	}
}
