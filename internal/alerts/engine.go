package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"krushnet/internal/policy"
	"krushnet/internal/store"
)

// Alert types.
const (
	TypeNewDevice    = "new_device"
	TypeBlocked      = "blocked"
	TypeUpstreamDown = "upstream_down"
	TypeDisk         = "disk"
	TypeTest         = "test"
)

var Types = []string{TypeNewDevice, TypeBlocked, TypeUpstreamDown, TypeDisk}

// SettingKey is where the notifier configuration is stored.
const SettingKey = "notifiers"

// Secret is shown instead of stored secrets in API responses; sending it back keeps the old value.
const Secret = "••••••••"

// BlockWindow is how long blocked-attempt alerts for one device are bundled together.
const BlockWindow = 15 * time.Minute

type Config struct {
	Email    EmailConfig    `json:"email"`
	Ntfy     NtfyConfig     `json:"ntfy"`
	Pushover PushoverConfig `json:"pushover"`
	Discord  DiscordConfig  `json:"discord"`
	// Routes maps alert type -> channel -> enabled. A missing type sends to every enabled channel.
	Routes map[string]map[string]bool `json:"routes"`
}

// Masked returns a copy with secrets replaced by Secret.
func (c Config) Masked() Config {
	mask := func(s string) string {
		if s == "" {
			return ""
		}
		return Secret
	}
	c.Email.Password = mask(c.Email.Password)
	c.Ntfy.Token = mask(c.Ntfy.Token)
	c.Pushover.AppToken = mask(c.Pushover.AppToken)
	c.Pushover.UserKey = mask(c.Pushover.UserKey)
	c.Discord.WebhookURL = mask(c.Discord.WebhookURL)
	return c
}

// MergeSecrets keeps old secrets wherever next still holds the Secret placeholder.
func (c Config) MergeSecrets(old Config) Config {
	keep := func(n *string, o string) {
		if *n == Secret {
			*n = o
		}
	}
	keep(&c.Email.Password, old.Email.Password)
	keep(&c.Ntfy.Token, old.Ntfy.Token)
	keep(&c.Pushover.AppToken, old.Pushover.AppToken)
	keep(&c.Pushover.UserKey, old.Pushover.UserKey)
	keep(&c.Discord.WebhookURL, old.Discord.WebhookURL)
	return c
}

func (c Config) notifiers() map[string]Notifier {
	m := map[string]Notifier{}
	if c.Email.Enabled {
		m[ChanEmail] = email{c.Email}
	}
	if c.Ntfy.Enabled {
		m[ChanNtfy] = ntfy{c.Ntfy}
	}
	if c.Pushover.Enabled {
		m[ChanPushover] = pushover{c.Pushover}
	}
	if c.Discord.Enabled {
		m[ChanDiscord] = discord{c.Discord}
	}
	return m
}

func (c Config) routed(alertType, channel string) bool {
	r, ok := c.Routes[alertType]
	if !ok {
		return true
	}
	return r[channel]
}

// DeviceInfo is what the engine needs to know about devices and groups.
type DeviceInfo interface {
	Get(id int64) (store.Device, bool)
}

type blockWindow struct {
	started time.Time
	extra   map[string]int // domain -> attempts after the first alert
}

type Engine struct {
	st      *store.Store
	devices DeviceInfo
	now     func() time.Time
	send    func(ctx context.Context, n Notifier, m Message) error // replaceable in tests

	mu          sync.Mutex
	cfg         Config
	groupAlerts map[int64]bool
	windows     map[int64]*blockWindow
	diskAlerted bool
}

func NewEngine(st *store.Store, devs DeviceInfo) *Engine {
	return &Engine{st: st, devices: devs, now: time.Now,
		send:    func(ctx context.Context, n Notifier, m Message) error { return n.Send(ctx, m) },
		windows: map[int64]*blockWindow{}, groupAlerts: map[int64]bool{}}
}

// Load reads the notifier config and group alert flags from the database.
func (e *Engine) Load(ctx context.Context) error {
	var cfg Config
	if v, err := e.st.GetSetting(ctx, SettingKey); err == nil {
		if err := json.Unmarshal([]byte(v), &cfg); err != nil {
			return fmt.Errorf("notifier settings: %w", err)
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	groups, err := e.st.ListGroups(ctx)
	if err != nil {
		return err
	}
	ga := map[int64]bool{}
	for _, g := range groups {
		ga[g.ID] = g.AlertOnBlock
	}
	e.mu.Lock()
	e.cfg, e.groupAlerts = cfg, ga
	e.mu.Unlock()
	return nil
}

func (e *Engine) Config() Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg
}

// SaveConfig validates and stores a new notifier config (secrets merged from the old one).
func (e *Engine) SaveConfig(ctx context.Context, next Config) (Config, error) {
	next = next.MergeSecrets(e.Config())
	if next.Email.Enabled && (next.Email.Host == "" || next.Email.From == "" || len(next.Email.To) == 0) {
		return next, errors.New("email needs a host, a from address and at least one recipient")
	}
	if next.Ntfy.Enabled && next.Ntfy.Topic == "" {
		return next, errors.New("ntfy needs a topic")
	}
	if next.Pushover.Enabled && (next.Pushover.AppToken == "" || next.Pushover.UserKey == "") {
		return next, errors.New("pushover needs an app token and a user key")
	}
	if next.Discord.Enabled && !strings.HasPrefix(next.Discord.WebhookURL, "https://") {
		return next, errors.New("discord needs an https webhook URL")
	}
	b, err := json.Marshal(next)
	if err != nil {
		return next, err
	}
	if err := e.st.SetSetting(ctx, SettingKey, string(b)); err != nil {
		return next, err
	}
	e.mu.Lock()
	e.cfg = next
	e.mu.Unlock()
	return next, nil
}

// Raise records an alert for the dashboard and delivers it to the routed channels in the background.
func (e *Engine) Raise(alertType string, deviceID int64, title, body string) {
	now := e.now()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := e.st.InsertAlert(ctx, store.Alert{TS: now.UnixMilli(), Type: alertType, DeviceID: deviceID, Message: title + ": " + body}); err != nil {
		slog.Error("store alert", "err", err)
	}
	cfg := e.Config()
	msg := Message{Type: alertType, Title: title, Body: body, TS: now}
	for name, n := range cfg.notifiers() {
		if !cfg.routed(alertType, name) {
			continue
		}
		go func(n Notifier) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := e.send(ctx, n, msg); err != nil {
				slog.Warn("alert delivery failed", "channel", n.Name(), "type", alertType, "err", err)
			}
		}(n)
	}
}

// Test sends a test message to one channel synchronously and returns the delivery error.
func (e *Engine) Test(ctx context.Context, channel string) error {
	n, ok := e.Config().notifiers()[channel]
	if !ok {
		return fmt.Errorf("%s is not enabled", channel)
	}
	return e.send(ctx, n, Message{Type: TypeTest, Title: "Test alert", Body: "krushnet can reach this channel.", TS: e.now()})
}

func deviceLabel(d store.Device) string {
	label := d.DisplayName()
	if d.IP != "" && label != d.IP {
		label += " (" + d.IP + ")"
	}
	return label
}

// NewDevice raises the new-device alert.
func (e *Engine) NewDevice(d store.Device) {
	body := fmt.Sprintf("%s joined the network.", deviceLabel(d))
	if d.MAC != "" && isRandomizedMAC(d.MAC) {
		body += " Its MAC address is randomized (phone private address); if this is a known device, merge it in the dashboard."
	}
	e.Raise(TypeNewDevice, d.ID, "New device", body)
}

// isRandomizedMAC reports whether the locally-administered bit is set.
func isRandomizedMAC(mac string) bool {
	if len(mac) < 2 {
		return false
	}
	var b byte
	if _, err := fmt.Sscanf(mac[:2], "%02x", &b); err != nil {
		return false
	}
	return b&0x02 != 0
}

func (e *Engine) UpstreamDown(err error) {
	e.Raise(TypeUpstreamDown, 0, "Upstream DNS unreachable", "Every upstream resolver failed; devices cannot resolve names. Last error: "+truncate(err.Error(), 300))
}

func (e *Engine) UpstreamRecovered() {
	e.Raise(TypeUpstreamDown, 0, "Upstream DNS recovered", "Name resolution is working again.")
}

// OnQuery is registered with the query logger. It alerts on rule blocks for devices
// (or their groups) that have blocked-attempt alerts turned on, bundling repeats.
func (e *Engine) OnQuery(q store.QueryEntry) {
	if q.Decision != "blocked" || q.Reason != policy.ReasonRule || q.DeviceID == 0 {
		return
	}
	d, ok := e.devices.Get(q.DeviceID)
	if !ok {
		return
	}
	e.mu.Lock()
	if !d.AlertOnBlock && !e.groupAlerts[d.GroupID] {
		e.mu.Unlock()
		return
	}
	now := e.now()
	if w, ok := e.windows[d.ID]; ok && now.Sub(w.started) < BlockWindow {
		w.extra[q.QName]++
		e.mu.Unlock()
		return
	}
	e.windows[d.ID] = &blockWindow{started: now, extra: map[string]int{}}
	e.mu.Unlock()
	e.Raise(TypeBlocked, d.ID, "Blocked site", fmt.Sprintf("%s tried to visit %s.", deviceLabel(d), q.QName))
}

// flushWindows sends a summary for bundling windows that have ended.
func (e *Engine) flushWindows() {
	now := e.now()
	type summary struct {
		dev   int64
		extra map[string]int
	}
	var due []summary
	e.mu.Lock()
	for id, w := range e.windows {
		if now.Sub(w.started) >= BlockWindow {
			if len(w.extra) > 0 {
				due = append(due, summary{id, w.extra})
			}
			delete(e.windows, id)
		}
	}
	e.mu.Unlock()
	for _, s := range due {
		d, _ := e.devices.Get(s.dev)
		domains := make([]string, 0, len(s.extra))
		total := 0
		for dom, n := range s.extra {
			domains = append(domains, dom)
			total += n
		}
		sort.Slice(domains, func(i, j int) bool { return s.extra[domains[i]] > s.extra[domains[j]] })
		if len(domains) > 10 {
			domains = append(domains[:10], fmt.Sprintf("and %d more", len(domains)-10))
		}
		e.Raise(TypeBlocked, s.dev, "More blocked attempts",
			fmt.Sprintf("%s made %d more blocked attempts in the last %d minutes: %s.",
				deviceLabel(d), total, int(BlockWindow.Minutes()), strings.Join(domains, ", ")))
	}
}

// CheckDisk raises a disk alert when free space crosses the threshold, once per episode.
func (e *Engine) CheckDisk(dir string) {
	free, total, err := diskSpace(dir)
	if err != nil || total == 0 {
		return
	}
	low := free < 1<<30 || float64(free)/float64(total) < 0.10
	e.mu.Lock()
	changed := low != e.diskAlerted
	e.diskAlerted = low
	e.mu.Unlock()
	if changed && low {
		e.Raise(TypeDisk, 0, "Disk space low", fmt.Sprintf("Only %.1f GB free on the krushnet data disk.", float64(free)/(1<<30)))
	}
}

// Run handles periodic work until ctx is done.
func (e *Engine) Run(ctx context.Context, dataDir string) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	diskEvery := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.flushWindows()
			if diskEvery%20 == 0 {
				e.CheckDisk(dataDir)
			}
			diskEvery++
		}
	}
}
