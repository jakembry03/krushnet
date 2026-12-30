package alerts

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"krushnet/internal/policy"
	"krushnet/internal/store"
)

type devMap map[int64]store.Device

func (m devMap) Get(id int64) (store.Device, bool) { d, ok := m[id]; return d, ok }

type sent struct {
	mu   sync.Mutex
	msgs []struct {
		ch string
		m  Message
	}
}

func (s *sent) record(_ context.Context, n Notifier, m Message) error {
	s.mu.Lock()
	s.msgs = append(s.msgs, struct {
		ch string
		m  Message
	}{n.Name(), m})
	s.mu.Unlock()
	return nil
}

func (s *sent) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.msgs)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met")
}

func setup(t *testing.T, devs devMap) (*Engine, *store.Store, *sent, *time.Time) {
	t.Helper()
	st, err := store.OpenPath(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := NewEngine(st, devs)
	now := time.Unix(1_800_000_000, 0)
	e.now = func() time.Time { return now }
	s := &sent{}
	e.send = s.record
	if err := e.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SaveConfig(context.Background(), Config{Ntfy: NtfyConfig{Enabled: true, Topic: "t"}}); err != nil {
		t.Fatal(err)
	}
	return e, st, s, &now
}

func TestBlockedBundling(t *testing.T) {
	devs := devMap{1: {ID: 1, Name: "Kid tablet", IP: "192.168.1.50", GroupID: 1, AlertOnBlock: true}, 2: {ID: 2, GroupID: 1}}
	e, st, s, now := setup(t, devs)
	blocked := func(dev int64, q string) store.QueryEntry {
		return store.QueryEntry{DeviceID: dev, QName: q, Decision: "blocked", Reason: policy.ReasonRule}
	}
	e.OnQuery(blocked(1, "games.example"))
	waitFor(t, func() bool { return s.count() == 1 })
	e.OnQuery(blocked(1, "games.example"))
	e.OnQuery(blocked(1, "other.example"))
	e.OnQuery(blocked(2, "games.example"))                                                                // alerts off for device 2
	e.OnQuery(store.QueryEntry{DeviceID: 1, QName: "x", Decision: "blocked", Reason: policy.ReasonGuard}) // guard: no alert
	time.Sleep(30 * time.Millisecond)
	if s.count() != 1 {
		t.Fatalf("repeats inside the window should be bundled; sent %d", s.count())
	}
	*now = now.Add(BlockWindow)
	e.flushWindows()
	waitFor(t, func() bool { return s.count() == 2 })
	if body := s.msgs[1].m.Body; body != "Kid tablet (192.168.1.50) made 2 more blocked attempts in the last 15 minutes: games.example, other.example." &&
		body != "Kid tablet (192.168.1.50) made 2 more blocked attempts in the last 15 minutes: other.example, games.example." {
		t.Errorf("summary body = %q", body)
	}
	alerts, _ := st.ListAlerts(context.Background(), 10)
	if len(alerts) != 2 {
		t.Errorf("dashboard alerts = %d", len(alerts))
	}

	// Group-level alerting.
	if _, err := st.DB.Exec("UPDATE groups SET alert_on_block = 1 WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	e.Load(context.Background())
	e.OnQuery(blocked(2, "games.example"))
	waitFor(t, func() bool { return s.count() == 3 })
}

func TestRoutingAndSecrets(t *testing.T) {
	e, _, s, _ := setup(t, devMap{})
	ctx := context.Background()
	cfg := Config{
		Ntfy:    NtfyConfig{Enabled: true, Topic: "t", Token: "secret-token"},
		Discord: DiscordConfig{Enabled: true, WebhookURL: "https://discord.example/hook"},
		Routes:  map[string]map[string]bool{TypeNewDevice: {ChanDiscord: true}},
	}
	if _, err := e.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	masked := e.Config().Masked()
	if masked.Ntfy.Token != Secret || masked.Discord.WebhookURL != Secret {
		t.Errorf("secrets not masked: %+v", masked)
	}
	// Saving the masked config back keeps the real secrets.
	if _, err := e.SaveConfig(ctx, masked); err != nil {
		t.Fatal(err)
	}
	if e.Config().Ntfy.Token != "secret-token" {
		t.Errorf("secret lost on round-trip: %q", e.Config().Ntfy.Token)
	}

	e.NewDevice(store.Device{ID: 3, MAC: "da:00:00:00:00:01", IP: "192.168.1.60"})
	waitFor(t, func() bool { return s.count() == 1 })
	if s.msgs[0].ch != ChanDiscord {
		t.Errorf("new_device should route only to discord, went to %s", s.msgs[0].ch)
	}
	e.UpstreamDown(context.DeadlineExceeded)
	waitFor(t, func() bool { return s.count() == 3 }) // unrouted type -> all enabled channels
}

func TestValidation(t *testing.T) {
	e, _, _, _ := setup(t, devMap{})
	if _, err := e.SaveConfig(context.Background(), Config{Discord: DiscordConfig{Enabled: true, WebhookURL: "http://insecure"}}); err == nil {
		t.Error("expected error for non-https discord webhook")
	}
	if _, err := e.SaveConfig(context.Background(), Config{Email: EmailConfig{Enabled: true}}); err == nil {
		t.Error("expected error for incomplete email config")
	}
}

func TestRandomizedMAC(t *testing.T) {
	if !isRandomizedMAC("da:a1:19:00:00:01") || isRandomizedMAC("00:1a:2b:3c:4d:5e") {
		t.Error("locally administered bit detection is wrong")
	}
}

func TestNtfyRequest(t *testing.T) {
	var gotTitle, gotAuth, gotBody, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTitle, gotAuth, gotPath = r.Header.Get("Title"), r.Header.Get("Authorization"), r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
	}))
	defer srv.Close()
	n := ntfy{NtfyConfig{Server: srv.URL, Topic: "family-net", Token: "tk"}}
	if err := n.Send(context.Background(), Message{Title: "New\r\ndevice", Body: "hello"}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/family-net" || gotTitle != "New  device" || gotAuth != "Bearer tk" || gotBody != "hello" {
		t.Errorf("path=%q title=%q auth=%q body=%q", gotPath, gotTitle, gotAuth, gotBody)
	}
}
