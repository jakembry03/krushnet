// Command krushnet runs the DNS filter, DHCP server, alerting and dashboard.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata" // schedules need zone data even in minimal containers

	"krushnet/internal/alerts"
	"krushnet/internal/api"
	"krushnet/internal/config"
	"krushnet/internal/devices"
	"krushnet/internal/dhcp"
	"krushnet/internal/dns"
	"krushnet/internal/neighbors"
	"krushnet/internal/policy"
	"krushnet/internal/querylog"
	"krushnet/internal/store"
	"krushnet/web"
)

var version = "dev"

func main() {
	cfgPath := flag.String("config", envOr("KRUSHNET_CONFIG", "config.yaml"), "path to the YAML config file")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}

	level := slog.LevelInfo
	if os.Getenv("KRUSHNET_DEBUG") != "" {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))

	if err := run(*cfgPath); err != nil {
		slog.Error("krushnet stopped", "err", err)
		os.Exit(1)
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func run(cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	loc, _ := cfg.Location()
	slog.Info("starting krushnet", "version", version, "config", cfgPath, "data_dir", cfg.DataDir, "timezone", loc.String())

	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	reg := devices.New(st)
	// On Linux, match a device's IPv4 and IPv6 addresses through the ARP/NDP table.
	if nt := neighbors.New(); nt != nil {
		reg.Neighbors = nt
	}
	// Device hostnames come from the router's reverse lookups until krushnet runs DHCP.
	// The LAN resolver (normally the router) names devices and answers the home
	// network's own names (alfred.lan, private reverse lookups).
	lan := cfg.DNS.LANResolver
	if lan == "" {
		lan = neighbors.DefaultGateway()
	}
	if lan == "off" {
		lan = ""
	}
	if lan != "" {
		reg.Hostnames = devices.RouterPTR{Server: lan, Timeout: time.Second}
		slog.Info("LAN resolver for device hostnames and local names", "server", lan)
	}
	if err := reg.Load(ctx); err != nil {
		return err
	}
	eng := policy.NewEngine(st, loc)
	if err := eng.Reload(ctx); err != nil {
		return err
	}
	alertEng := alerts.NewEngine(st, reg)
	if err := alertEng.Load(ctx); err != nil {
		return err
	}
	// New devices are first seen on the DNS path; alert off that path.
	reg.OnNew = func(d store.Device) { go alertEng.NewDevice(d) }
	// Merged duplicates move device rules; apply them.
	reg.OnMerged = func() {
		if err := eng.Reload(context.Background()); err != nil {
			slog.Error("reload policy after device merge", "err", err)
		}
	}

	qlog := querylog.New(st, loc)
	qlog.OnEntry(alertEng.OnQuery)

	var ups []dns.Upstream
	for _, u := range cfg.DNS.Upstreams {
		up, err := dns.NewUpstream(u, cfg.DNS.Timeout.Duration)
		if err != nil {
			return err
		}
		ups = append(ups, up)
	}
	resolver := dns.NewResolver(ups)
	resolver.OnAllFailed = func(err error) { go alertEng.UpstreamDown(err) }
	resolver.OnRecovered = func() { go alertEng.UpstreamRecovered() }
	cache := dns.NewCache(cfg.DNS.CacheSize)
	var localUp dns.Upstream
	var localZones *dns.LocalZones
	if lan != "" {
		addr := lan
		if _, _, err := net.SplitHostPort(addr); err != nil {
			addr = net.JoinHostPort(addr, "53")
		}
		if localUp, err = dns.NewUpstream(config.Upstream{Name: "lan", Type: "udp", Address: addr}, 2*time.Second); err != nil {
			return err
		}
		localZones = dns.NewLocalZones(append(cfg.DNS.LocalDomains, cfg.DHCP.Domain)...)
	}

	var wg sync.WaitGroup
	bg := func(fn func()) {
		wg.Add(1)
		go func() { defer wg.Done(); fn() }()
	}
	// The logger drains on its own context so entries from in-flight queries are kept.
	logCtx, stopLog := context.WithCancel(context.Background())
	var logWG sync.WaitGroup
	logWG.Add(1)
	go func() { defer logWG.Done(); qlog.Run(logCtx) }()

	bg(func() { reg.Run(ctx, 30*time.Second) })
	bg(func() { alertEng.Run(ctx, cfg.DataDir) })
	bg(func() { maintenance(ctx, st, loc) })

	handler := &dns.Handler{
		Policy: eng, Devices: reg, Cache: cache, Resolver: resolver, Log: qlog,
		BlockTTL: cfg.DNS.BlockTTL, Timeout: cfg.DNS.Timeout.Duration, Now: time.Now,
		Local: localUp, LocalZones: localZones,
	}
	dnsSrv, err := dns.Start(cfg.DNS.Listen, handler)
	if err != nil {
		stopLog()
		return fmt.Errorf("dns listen on %s: %w (is systemd-resolved still using port 53?)", cfg.DNS.Listen, err)
	}
	slog.Info("dns server listening", "addr", cfg.DNS.Listen, "upstreams", len(ups))

	var dhcpSrv *dhcp.Server
	if cfg.DHCP.Enabled {
		dhcpSrv, err = dhcp.New(ctx, cfg.DHCP, st, reg)
		if err != nil {
			dnsSrv.Shutdown(context.Background())
			stopLog()
			return err
		}
		if err := dhcpSrv.Start(); err != nil {
			dnsSrv.Shutdown(context.Background())
			stopLog()
			return err
		}
	}

	ui := web.UI()
	if ui == nil {
		slog.Warn("web UI not built; only the API is served (run `npm run build` in web/)")
	}
	a := api.New(api.Deps{
		Store: st, Devices: reg, Policy: eng, Alerts: alertEng, Log: qlog,
		Resolver: resolver, Cache: cache, DHCP: dhcpSrv, Location: loc,
		Version: version, SecureCookie: cfg.HTTP.SecureCookie, UI: ui,
	})
	h := a.Handler()
	var servers []*http.Server
	errc := make(chan error, len(cfg.HTTP.Listen))
	var runErr error
	for _, addr := range cfg.HTTP.Listen {
		// Bind first so "listening" is only logged once the port is really ours.
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			runErr = fmt.Errorf("dashboard listen on %s: %w (is another service using this port? change http.listen in config.yaml)", addr, err)
			break
		}
		srv := &http.Server{
			Addr: addr, Handler: h,
			ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second,
		}
		servers = append(servers, srv)
		slog.Info("dashboard listening", "addr", ln.Addr().String())
		go func() {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- fmt.Errorf("dashboard on %s: %w", srv.Addr, err)
			}
		}()
	}

	if runErr == nil {
		select {
		case <-ctx.Done():
			slog.Info("shutting down")
		case runErr = <-errc:
		}
	}
	stop()

	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, srv := range servers {
		srv.Shutdown(shutCtx)
	}
	if dhcpSrv != nil {
		dhcpSrv.Close()
	}
	dnsSrv.Shutdown(shutCtx)
	wg.Wait()
	stopLog()
	logWG.Wait()
	return runErr
}

// maintenance prunes old history every six hours and vacuums weekly.
func maintenance(ctx context.Context, st *store.Store, loc *time.Location) {
	const lastVacuumKey = "last_vacuum"
	runOnce := func() {
		days := api.RetentionDays(ctx, st)
		cutoff := time.Now().AddDate(0, 0, -days)
		n, err := st.Prune(ctx, cutoff, loc)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("prune history", "err", err)
			}
			return
		}
		if n > 0 {
			slog.Info("pruned query history", "rows", n, "retention_days", days)
		}
		now := strconv.FormatInt(time.Now().Unix(), 10)
		v, err := st.GetSetting(ctx, lastVacuumKey)
		if err != nil {
			// New database: nothing to compact yet. Start the weekly clock now.
			st.SetSetting(ctx, lastVacuumKey, now)
			return
		}
		last, _ := strconv.ParseInt(v, 10, 64)
		if time.Since(time.Unix(last, 0)) > 7*24*time.Hour {
			if err := st.Vacuum(ctx); err != nil {
				if ctx.Err() == nil { // an interrupted vacuum during shutdown is not an error
					slog.Error("vacuum", "err", err)
				}
				return
			}
			st.SetSetting(ctx, lastVacuumKey, now)
		}
	}
	runOnce()
	t := time.NewTicker(6 * time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			runOnce()
		}
	}
}
