# CLAUDE.md

Context for Claude Code sessions working on krushnet. Read this before changing anything.

## What this is

krushnet is a self-hosted DNS filter and monitor for a **home/family network**. One Go binary runs:
- a filtering DNS forwarder (port 53)
- an optional DHCPv4 server (port 67)
- the alert engine
- a React dashboard embedded with `go:embed` (port 8080)

It's deployed with Docker Compose (host networking) on a spare Linux PC that sits beside an ISP router.

Scope decisions that were made on purpose, so don't reverse them without the owner agreeing:
- It's a DNS server, never an inline gateway. If it crashes, routing keeps working.
- Visibility stops at domain names. No HTTPS interception, no full URLs.
- No subscribed category lists (ads, adult and so on). Blocking is the manual rules only.
- Bypass prevention is "casual": DHCP hands out only krushnet as DNS, plus the bypass guard. VPNs and hotspots are out of scope.

## Changelog rule (required)

**Every change that affects behavior, configuration, the API, the database, deployment or docs gets an entry under `## [Unreleased]` in `CHANGELOG.md`, in the same commit.** Use the Keep a Changelog headings (Added, Changed, Deprecated, Removed, Fixed, Security).
- Write entries for the person running krushnet at home. Say what changed for them, not which function moved.
- Pure refactors, test-only changes and typo fixes need no entry.
- Anything that breaks an existing install (config key renamed, a migration needing manual steps, an endpoint removed) goes under **Changed** or **Removed**, starts with `**Breaking:**`, and includes upgrade steps.
- Don't cut a release (rename Unreleased to a version, bump versions, tag) unless the owner asks. The steps are at the bottom of `CHANGELOG.md`. The version lives in two places, `web/package.json` and `deploy/docker-compose.yml` (`build.args.VERSION`); keep them in step.

## Commands

```bash
# Backend (Go 1.27+). Build the UI first or the binary serves only the API.
go vet ./...
go test ./...
gofmt -l .                                   # must print nothing

# Frontend (Node 24+)
cd web && npm ci
npm run build                                # tsc type check + vite build into web/dist
npm run dev                                  # hot reload, proxies /api to 127.0.0.1:8080

# Run locally on unprivileged ports
go run ./cmd/krushnet -config config.yaml    # set dns.listen ":15353", http.listen ["127.0.0.1:8088"]

# Cross-compile for the server
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/krushnet

# Deploy
cd deploy && docker compose up -d --build
```

On Windows, port 5353 is taken by mDNS, so use 15353 for local DNS testing. `nslookup -port=` is unreliable; use `dig` or a small `miekg/dns` client.

## Layout

| Path | Responsibility |
|---|---|
| `cmd/krushnet/main.go` | Wiring, graceful shutdown, the retention/vacuum job. Embeds `time/tzdata`. |
| `internal/config` | YAML config + `KRUSHNET_*` env overrides, validation. |
| `internal/store` | SQLite (`modernc.org/sqlite`, no cgo). Schema in a `migrations` slice keyed by `PRAGMA user_version`. |
| `internal/policy` | Domain normalization, suffix matching, precedence, schedules, pause, bypass guard. Hot path: an immutable snapshot swapped atomically on `Reload`. |
| `internal/dns` | `miekg/dns` server, handler, LRU cache, DoH/DoT/UDP upstreams, failover `Resolver`. |
| `internal/devices` | In-memory registry (IP/MAC/id → device). `ForIP` is on the DNS hot path and takes only a read lock for known IPs. |
| `internal/neighbors` | Reads the Linux ARP/NDP neighbor table over netlink (stdlib `syscall`), so the registry can map any IPv4/IPv6 address to a MAC. `New()` returns nil off Linux. |
| `internal/dhcp` | `Pool` (pure lease logic, unit-tested) + `Server` (`insomniacslk/dhcp` server4). |
| `internal/querylog` | Buffered channel → batched inserts + rollups; fans out to WebSocket subscribers and `OnEntry` listeners (alerts). |
| `internal/alerts` | Alert engine (dashboard rows, block-bundling windows, disk check) + notifiers. |
| `internal/api` | chi router, auth/sessions/CSRF, REST handlers, `/api/live` WebSocket, SPA file server. |
| `web/` | React 19 + TypeScript + Vite. `web/embed.go` embeds `web/dist`. Hash routing, no router library. |

## How the pieces interact

The DNS path, per query:
1. `devices.ForIP`
2. `policy.Evaluate`
3. if blocked, a synthesized reply; otherwise the cache, then `Resolver.Exchange`. Local names (`LocalZones`: `.lan`, single-label names, private reverse zones and similar) go to `Handler.Local` (the LAN resolver) instead, and never fall back to the internet upstreams.
4. write the reply, then `querylog.Add`, which never blocks

Database writes never happen on this path except the first time an unknown IP is seen.

**Device identity.** A device is one MAC with many addresses. When an unknown IP queries, `ForIP` looks up its MAC in the neighbor table, outside the lock. If the address is on-link with no entry yet, it probes and waits up to `ProbeWait`. It then links the IP to the device that owns that MAC. If no device owns it, an IP-only device with a sibling address adopts the MAC; failing that, it creates a new device. Address aliases live only in memory (`byIP`), and `devices.ip` stores one display address, IPv4 preferred. `SyncNeighbors` runs every 30s and never creates devices. It does auto-merge **unnamed, MAC-less** devices whose address belongs to a known MAC: it flushes, merges, reloads, then calls `OnMerged`, which reloads the policy. Hostnames: `RefreshHostnames` runs after each sync and asks `dns.lan_resolver` (default: the default gateway from `/proc/net/route`) for the PTR of a device's IPv4 address. A non-empty answer overwrites `hostname`, an empty one never clears it, and `name` (the user's friendly name) is never touched. Off-link clients (WireGuard, Tailscale, loopback) stay IP-only.

**After any change to rules, schedules or the bypass-guard setting, call `Policy.Reload`.** After group changes, also call `Alerts.Load`, which caches group alert flags. After merging or deleting devices, call `Devices.FlushSeen` first and `Devices.Load` afterwards. The API handlers already do all of this; follow the same pattern for new endpoints.

## Conventions and gotchas

- **Rule semantics:**
  - A pattern is stored normalized (`policy.NormalizePattern`) and covers the domain and all its subdomains. There are no mid-label wildcards.
  - Precedence is device > group > global > bypass guard, and allow beats block at the same level.
  - Changing this changes what children can reach. Treat it as a breaking behavior change and add tests in `internal/policy/policy_test.go`.
- **Blocked replies:**
  - Bypass-guard hits must answer **NXDOMAIN**, not `0.0.0.0`. The Firefox canary and iCloud Private Relay treat "has an address" as "keep bypassing".
  - HTTPS/SVCB queries for blocked names get an empty NOERROR.
- **Schedules:** times are minutes after midnight in the configured `timezone`, and `end < start` means the window runs overnight. The early-morning part belongs to the *previous* day's selection. The Docker image has no system zone database, so the binary embeds `time/tzdata`; don't remove it.
- **API:**
  - Every state-changing request needs the `X-CSRF-Token` header (from `/api/session` or the login response).
  - JSON bool fields that default to true must be decoded through a pointer. This bit us once: rules created without `"enabled"` were saved as disabled.
  - Never return notifier secrets. Use `alerts.Config.Masked()` and `MergeSecrets`.
- **Store:** add schema changes as a **new** entry appended to `migrations` in `internal/store/store.go`. Never edit an existing one, because deployed databases have already run it. Note the migration in the changelog.
- **TLS:** outbound connections default to TLS 1.3; 1.2 is only an explicit per-connection opt-in (`allow_tls12`). Keep it that way.
- **Frontend:**
  - `web/dist/.gitkeep` must exist for `go:embed` to compile on a fresh clone; the `build` script recreates it.
  - Chart colors use the validated `--series-1` and `--series-2` CSS variables in `styles.css`, with separate light and dark values. Allowed is blue, blocked is orange, everywhere.
  - Don't add `confirm()` dialogs to flows that browser automation is expected to drive.
- **Privacy:** this logs a family's browsing. Don't add features that send query data off the box (telemetry, cloud sync, third-party analytics) unless the owner asks. Alerts send only what the owner configured.
- **Commits:** end commit messages with a `Co-Authored-By` trailer for the model that helped. Don't commit `config.yaml`, `data/` or built binaries; they're gitignored.

## Verifying a change

1. Run `go vet ./... && go test ./...`, then `cd web && npm run build`.
2. For DNS or policy changes: run locally on high ports, query with a DNS client, and check the Live page.
3. For UI changes: build, run the binary, and look at the affected page in both light and dark mode. Do a full page reload; a hash-only navigation keeps the old bundle.
4. For DHCP changes: unit tests in `internal/dhcp`, then a VM or spare device on an isolated network. Never test a new DHCP build on the live home LAN first.
