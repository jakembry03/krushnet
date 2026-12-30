# krushnet

A self-hosted DNS filter and monitor for a home network. It shows which device looked up which site and when, and blocks sites per device or per group, with schedules.

- **DNS filter.** Answers every device's lookups and forwards allowed ones to Cloudflare/Quad9 over encrypted DoH or DoT, with caching and failover. Blocked names get `0.0.0.0`.
- **DHCP server.** Hands out addresses with krushnet as the only DNS server, and names devices by MAC and hostname.
- **Rules.**
  - Block or allow a domain and all its subdomains, for everyone, a group or one device.
  - Rules can apply always or on a schedule (for example school nights 21:00–07:00).
  - Precedence: device beats group beats everyone, and allow beats block.
- **Pause** a device's internet for 30 minutes, an hour, until morning, or until resumed.
- **Bypass guard.** Blocks public DNS-over-HTTPS services, Firefox's automatic DoH and iCloud Private Relay so devices can't route around the filter.
- **Dashboard.**
  - Live feed, per-device history with search, daily charts and top domains.
  - Password-protected, with argon2id hashes, CSRF protection and login rate limiting.
- **Alerts.** New device joined, blocked attempts (bundled per 15 minutes), upstream DNS down, low disk. Sent by email, ntfy, Pushover or Discord, and listed in the dashboard.
- **History** is kept for 30 days by default (configurable) in SQLite.

Visibility stops at domain names. krushnet doesn't decrypt HTTPS, so it sees `youtube.com`, not which video. VPNs, phone hotspots and DNS hard-coded inside apps can still get around it.

## Install

See **[docs/SETUP.md](docs/SETUP.md)**. In short, on an Ubuntu/Debian box with a static IP:

```bash
cd deploy
cp ../config.example.yaml config.yaml   # set timezone; DHCP stays off until cut-over
sudo docker compose up -d --build
# open http://<server-ip>:8080 and create the admin account
```

## Development

Requires Go 1.27+ and Node 24+.

```bash
cd web && npm ci && npm run build && cd ..   # build the UI (embedded into the binary)
go test ./...
go run ./cmd/krushnet -config config.yaml    # use high ports locally, e.g. dns.listen ":15353"
cd web && npm run dev                        # UI with hot reload, proxied to :8080
```

| Path | What it is |
|---|---|
| `cmd/krushnet` | main: wiring, shutdown, retention job |
| `internal/dns` | DNS server and handler, LRU cache, DoH/DoT/UDP upstreams with failover |
| `internal/policy` | domain matching, rule precedence, schedules, pause, bypass guard |
| `internal/dhcp` | DHCPv4 server and lease pool |
| `internal/devices` | in-memory device registry (IP ↔ MAC ↔ device) |
| `internal/querylog` | batched query log writer, live-feed fan-out |
| `internal/alerts` | alert engine and notifiers |
| `internal/api` | REST API, auth, WebSocket live feed |
| `internal/store` | SQLite schema, migrations, queries |
| `web/` | React + TypeScript dashboard |
