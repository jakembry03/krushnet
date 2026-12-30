package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"testing"
	"time"

	"krushnet/internal/alerts"
	"krushnet/internal/devices"
	"krushnet/internal/dns"
	"krushnet/internal/policy"
	"krushnet/internal/querylog"
	"krushnet/internal/store"
)

type testEnv struct {
	t    *testing.T
	srv  *httptest.Server
	c    *http.Client
	csrf string
	st   *store.Store
	reg  *devices.Registry
	eng  *policy.Engine
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	st, err := store.OpenPath(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	reg := devices.New(st)
	eng := policy.NewEngine(st, time.UTC)
	eng.Reload(ctx)
	al := alerts.NewEngine(st, reg)
	al.Load(ctx)
	a := New(Deps{
		Store: st, Devices: reg, Policy: eng, Alerts: al, Log: querylog.New(st, time.UTC),
		Resolver: dns.NewResolver(nil), Cache: dns.NewCache(10), Location: time.UTC, Version: "test",
	})
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	return &testEnv{t: t, srv: srv, c: &http.Client{Jar: jar}, st: st, reg: reg, eng: eng}
}

func (e *testEnv) do(method, path string, body any, out any) int {
	e.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, r)
	req.Header.Set("Content-Type", "application/json")
	if e.csrf != "" {
		req.Header.Set(csrfHeader, e.csrf)
	}
	resp, err := e.c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func (e *testEnv) setup() {
	e.t.Helper()
	var out map[string]string
	if code := e.do("POST", "/api/setup", credentials{"admin", "correct horse battery"}, &out); code != 200 {
		e.t.Fatalf("setup: %d %v", code, out)
	}
	e.csrf = out["csrf"]
}

func TestPasswordHash(t *testing.T) {
	h, err := HashPassword("hunter2-hunter2")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword("hunter2-hunter2", h) || VerifyPassword("hunter2-hunter3", h) || VerifyPassword("x", "garbage") {
		t.Error("argon2id verify is wrong")
	}
}

func TestSetupLoginCSRF(t *testing.T) {
	e := newEnv(t)
	var st map[string]bool
	e.do("GET", "/api/setup", nil, &st)
	if !st["needs_setup"] {
		t.Fatal("fresh install should need setup")
	}
	if code := e.do("GET", "/api/devices", nil, nil); code != 401 {
		t.Errorf("unauthenticated request: %d", code)
	}
	if code := e.do("POST", "/api/setup", credentials{"admin", "short"}, nil); code != 400 {
		t.Errorf("short password accepted: %d", code)
	}
	e.setup()
	if code := e.do("POST", "/api/setup", credentials{"evil", "another long password"}, nil); code != 409 {
		t.Errorf("second setup should be refused: %d", code)
	}
	if code := e.do("GET", "/api/devices", nil, nil); code != 200 {
		t.Errorf("authenticated GET: %d", code)
	}
	csrf := e.csrf
	e.csrf = ""
	if code := e.do("POST", "/api/groups", store.Group{Name: "Kids"}, nil); code != 403 {
		t.Errorf("POST without CSRF token: %d", code)
	}
	e.csrf = "wrong"
	if code := e.do("POST", "/api/groups", store.Group{Name: "Kids"}, nil); code != 403 {
		t.Errorf("POST with wrong CSRF token: %d", code)
	}
	e.csrf = csrf
	if code := e.do("POST", "/api/groups", store.Group{Name: "Kids"}, nil); code != 201 {
		t.Errorf("POST with CSRF token: %d", code)
	}
	if code := e.do("POST", "/api/logout", nil, nil); code != 204 {
		t.Errorf("logout: %d", code)
	}
	if code := e.do("GET", "/api/devices", nil, nil); code != 401 {
		t.Errorf("after logout: %d", code)
	}

	// Login, then rate limiting after repeated failures.
	var out map[string]string
	if code := e.do("POST", "/api/login", credentials{"admin", "correct horse battery"}, &out); code != 200 {
		t.Fatalf("login: %d", code)
	}
	for i := 0; i < maxFailures; i++ {
		if code := e.do("POST", "/api/login", credentials{"admin", "wrong password!"}, nil); code != 401 {
			t.Fatalf("bad login %d: %d", i, code)
		}
	}
	if code := e.do("POST", "/api/login", credentials{"admin", "correct horse battery"}, nil); code != 429 {
		t.Errorf("should be rate limited even with the right password: %d", code)
	}
}

func TestRulesPauseAndValidation(t *testing.T) {
	e := newEnv(t)
	e.setup()
	ctx := context.Background()
	dev := e.reg.ForIP(ctx, "192.168.1.50")

	var g store.Group
	e.do("POST", "/api/groups", store.Group{Name: "Kids"}, &g)
	if code := e.do("PATCH", "/api/devices/"+itoa(dev.ID), map[string]any{"name": "Tablet", "group_id": g.ID}, nil); code != 200 {
		t.Fatalf("assign group: %d", code)
	}
	if code := e.do("PATCH", "/api/devices/"+itoa(dev.ID), map[string]any{"group_id": 999}, nil); code != 400 {
		t.Errorf("unknown group accepted: %d", code)
	}

	var rule store.Rule
	code := e.do("POST", "/api/rules", map[string]any{"pattern": "https://www.TikTok.com/foo", "action": "block", "scope": "group", "scope_id": g.ID}, &rule)
	if code != 201 || rule.Pattern != "www.tiktok.com" {
		t.Fatalf("create rule: %d %+v", code, rule)
	}
	for _, bad := range []map[string]any{
		{"pattern": "foo.*.com", "action": "block", "scope": "global"},
		{"pattern": "a.com", "action": "nope", "scope": "global"},
		{"pattern": "a.com", "action": "block", "scope": "device", "scope_id": 12345},
		{"pattern": "a.com", "action": "block", "scope": "global", "schedule_id": 77},
	} {
		if code := e.do("POST", "/api/rules", bad, nil); code != 400 {
			t.Errorf("invalid rule %v accepted: %d", bad, code)
		}
	}

	d, _ := e.reg.Get(dev.ID)
	if dec := e.eng.Evaluate(d, "www.tiktok.com", time.Now()); !dec.Blocked {
		t.Error("rule created via API should take effect immediately")
	}

	if code := e.do("POST", "/api/devices/"+itoa(dev.ID)+"/pause", map[string]any{"minutes": 30}, nil); code != 200 {
		t.Fatalf("pause: %d", code)
	}
	d, _ = e.reg.Get(dev.ID)
	if dec := e.eng.Evaluate(d, "example.com", time.Now()); dec.Reason != policy.ReasonPaused {
		t.Errorf("paused device should be blocked: %+v", dec)
	}
	e.do("POST", "/api/devices/"+itoa(dev.ID)+"/pause", map[string]any{"resume": true}, nil)
	d, _ = e.reg.Get(dev.ID)
	if dec := e.eng.Evaluate(d, "example.com", time.Now()); dec.Blocked {
		t.Errorf("resumed device should not be blocked: %+v", dec)
	}

	// Deleting the group removes its rules and moves the device to Default.
	if code := e.do("DELETE", "/api/groups/"+itoa(g.ID), nil, nil); code != 204 {
		t.Fatalf("delete group: %d", code)
	}
	d, _ = e.reg.Get(dev.ID)
	if d.GroupID != 1 {
		t.Errorf("device group after delete = %d", d.GroupID)
	}
	if code := e.do("DELETE", "/api/groups/1", nil, nil); code != 400 {
		t.Errorf("Default group deletion: %d", code)
	}

	// Notifier secrets are masked in responses.
	e.do("PUT", "/api/notifiers", alerts.Config{Ntfy: alerts.NtfyConfig{Enabled: true, Topic: "t", Token: "s3cret"}}, nil)
	var nres struct {
		Config alerts.Config `json:"config"`
	}
	e.do("GET", "/api/notifiers", nil, &nres)
	if nres.Config.Ntfy.Token != alerts.Secret {
		t.Errorf("token leaked: %q", nres.Config.Ntfy.Token)
	}
}

func TestMergeDevices(t *testing.T) {
	e := newEnv(t)
	e.setup()
	ctx := context.Background()
	a := e.reg.ForIP(ctx, "192.168.1.10")
	b := e.reg.ForIP(ctx, "192.168.1.11")
	if err := e.st.InsertQueries(ctx, []store.QueryEntry{{TS: time.Now().UnixMilli(), DeviceID: b.ID, ClientIP: b.IP, QName: "x.example", QType: "A", Decision: "allowed"}}, time.UTC); err != nil {
		t.Fatal(err)
	}
	if code := e.do("POST", "/api/devices/"+itoa(b.ID)+"/merge", map[string]any{"into": a.ID}, nil); code != 200 {
		t.Fatalf("merge: %d", code)
	}
	if _, ok := e.reg.Get(b.ID); ok {
		t.Error("merged device should be gone")
	}
	qs, _ := e.st.SearchQueries(ctx, store.QueryFilter{DeviceID: a.ID})
	if len(qs) != 1 {
		t.Errorf("history should move to the target device, got %d", len(qs))
	}
	// b's IP now belongs to a, since b was seen more recently.
	if d := e.reg.ForIP(ctx, "192.168.1.11"); d.ID != a.ID {
		t.Errorf("IP lookup after merge gives device %d, want %d", d.ID, a.ID)
	}
}

func itoa(n int64) string { return json.Number(jsonInt(n)).String() }

func jsonInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
