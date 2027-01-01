# Changelog

All notable changes to krushnet are recorded here, newest first.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow [Semantic Versioning](https://semver.org/spec/v2.0.0.html):

- **MAJOR** (`1.0.0` → `2.0.0`): a change that breaks an existing install. Examples: a config key renamed or removed, a database change that needs manual steps, an API endpoint removed.
- **MINOR** (`0.1.0` → `0.2.0`): a new feature that keeps existing installs working.
- **PATCH** (`0.1.0` → `0.1.1`): bug fixes and small improvements only.

While the version is below `1.0.0`, a MINOR bump may also carry breaking changes. They are always listed under **Changed** or **Removed** with an upgrade note.

Each change goes under one of these headings:
- **Added:** new features.
- **Changed:** changes to existing behavior.
- **Deprecated:** features that will be removed later.
- **Removed:** features that are gone.
- **Fixed:** bug fixes.
- **Security:** vulnerability fixes and hardening.

New changes go under **[Unreleased]** until a version is cut. See [How to release](#how-to-release) at the bottom.

---

## [Unreleased]

### Added
- **Device names from your router.** krushnet now asks your router for each device's hostname, the name it gave when it asked for an address, so devices show up as "Batman" or "Nightwing" instead of an IP address. This works even while the router still runs DHCP. Names show up within about a minute and are refreshed every 6 hours. A friendly name you type in the dashboard always wins and is never overwritten. The router is found automatically; set `dns.lan_resolver` in `config.yaml` to use a different server, or `off` to turn it off.
- **Duplicate devices clean themselves up.** An entry krushnet created for one of a device's IPv6 addresses before it knew the device's MAC is now merged into the real device automatically, with its history and rules. Entries you have renamed are never merged automatically.
- The device picker in **Rules** is sorted by name and shows each device's address next to its name.
- **One device, many addresses.** krushnet now reads the server's ARP/IPv6 neighbor table to learn each device's MAC address. A computer or phone that looks things up over both IPv4 and IPv6 now shows up as one device, even as its temporary IPv6 addresses change every day. Before this, every IPv6 address became a separate "new device" with its own alert, so per-device rules, pauses and history only covered part of what the device did. This works without krushnet's DHCP being on, and devices that already exist pick up their MAC automatically within about 30 seconds of starting the new version. Linux only; nothing to configure.
- `CHANGELOG.md` to track version history.
- `CLAUDE.md` with project context and conventions for collaborators using Claude Code.

### Fixed
- **Duplicate-device cleanup and weekly database compaction failed in Docker** with `disk I/O error (6410)`, because the read-only container had no writable temp folder for SQLite. `deploy/docker-compose.yml` now gives the container a small in-memory `/tmp`. To pick this up, pull and run `sudo docker compose up -d --build` in `deploy/`.
- **Local names work again on filtered devices.** Before this, a device using krushnet couldn't reach home-network names like `alfred.lan`, or a bare name like `alfred`. krushnet sent them to Cloudflare, which doesn't know them. krushnet now sends your home network's own names (`.lan`, `.home.arpa`, `.localdomain`, `.internal`, single-word names, and reverse lookups of private addresses) to your router, which answers them. These names no longer leave your network. Block rules still apply to them. If the router is unreachable they fail instead of going to the internet. This uses the same `dns.lan_resolver` as device hostnames. Add other domains with the new `dns.local_domains` setting.
- The dashboard no longer logs "dashboard listening" before its port is actually open. If the port is taken (for example by another service on 8080), krushnet now stops with one clear error naming the port and the `http.listen` setting to change.
- A new install no longer compacts its empty database at first start. Previously, if startup failed, this showed up as a misleading `vacuum err="context canceled"` error. Interrupted cleanup during shutdown is no longer logged as an error.

---

## [0.1.0] - 2026-12-29

First release: a home DNS filter, DHCP server and dashboard in one Go binary, deployed with Docker Compose.

### Added
- **DNS filtering.**
  - Forwards queries over DNS-over-HTTPS, DNS-over-TLS or plain DNS, trying upstreams in order. One that fails twice is skipped for 30 seconds.
  - Caches answers in an LRU cache that respects record TTLs, including negative answers.
  - Blocked names get `0.0.0.0`, `::`, an empty answer for HTTPS/SVCB records, and NXDOMAIN for other record types.
- **Rules.**
  - Block or allow a domain and all its subdomains, for everyone, a group or a single device.
  - A device rule beats a group rule, which beats a rule for everyone. Within one level, allow beats block.
  - Rules accept pasted URLs (`https://www.site.com/page` becomes `www.site.com`).
- **Schedules:** weekly time windows, including ones that run overnight (for example school nights 21:00–07:00), that make a rule apply only at those times.
- **Pause a device's internet:** 30 minutes, 1 hour, until 7am tomorrow, or until resumed.
- **Bypass guard:** on by default, it blocks public DoH/DoT providers, Firefox's automatic DoH (canary domain) and iCloud Private Relay, answering NXDOMAIN. An allow rule overrides it for a device.
- **DHCPv4 server.**
  - Hands out leases with krushnet as the only DNS server, and supports static reservations.
  - Leases are persisted and survive restarts.
  - NAKs requests for addresses outside its range, which makes devices migrate cleanly from the ISP router.
- **Device registry.**
  - Identifies devices by MAC (from DHCP) or by IP.
  - Duplicate devices can be merged (for example a phone using a private Wi-Fi address), and the new-device alert flags randomized MACs.
- **Query log.** Stored in SQLite, written in batches off the DNS path, with daily rollups per device and domain. A retention job prunes it (30 days by default, adjustable) and vacuums weekly.
- **Alerts.**
  - Triggers: new device, blocked attempt (for devices or groups with alerts on, bundled into one alert per device per 15 minutes), upstream DNS down or recovered, and low disk space.
  - Delivered by email (SMTP), ntfy, Pushover and Discord, plus the dashboard, with routing per alert type and a test button per channel.
- **Web dashboard** (React + TypeScript, embedded in the binary). Pages:
  - Live feed (WebSocket) with one-click blocking
  - Devices
  - Groups
  - Rules
  - Schedules
  - History, with a daily chart, top domains, top blocked and search
  - Alerts
  - Settings

  It follows the OS light/dark setting.
- **Deployment.** Multi-stage `Dockerfile` (distroless runtime), `deploy/docker-compose.yml` with host networking, `config.example.yaml`, and a step-by-step `docs/SETUP.md` that covers cut-over, rollback and Tailscale remote access.

### Security
- **Admin login.** Passwords are hashed with argon2id, and logins are rate-limited (5 failures in 15 minutes per IP).
- **Sessions.** Stored as SHA-256 hashes in HttpOnly SameSite=Strict cookies, with a per-session CSRF token required on every state-changing request.
- **Response headers.** A strict Content-Security-Policy and no framing.
- **Notifier secrets.** Never returned by the API; they're masked as `••••••••` and kept when the masked value is saved back.
- **TLS.** Upstream DNS and SMTP connections require TLS 1.3 by default; TLS 1.2 is an explicit opt-in per upstream or mail server.
- **Container.** Drops every Linux capability except `NET_BIND_SERVICE` and `NET_RAW`, with a read-only root filesystem and `no-new-privileges`.

[Unreleased]: https://github.com/jakembry03/krushnet/compare/v0.1.0...HEAD
[0.1.0]: https://github.com/jakembry03/krushnet/releases/tag/v0.1.0

---

## How to release

1. Decide the new version from the **[Unreleased]** entries, using the rules at the top.
2. In this file:
   - Rename `## [Unreleased]` to `## [X.Y.Z] - YYYY-MM-DD` and add a new empty `## [Unreleased]` above it.
   - Add a one-line summary under the version heading if it helps.
   - Update the comparison links at the bottom of the version list.
3. Set the version in both places that hold it:
   - `web/package.json` → `"version"`
   - `deploy/docker-compose.yml` → `build.args.VERSION`

   It appears in the dashboard under Settings → System.
4. Commit as `Release vX.Y.Z`, then tag and push:
   ```bash
   git tag -a vX.Y.Z -m "vX.Y.Z"
   git push origin main --tags
   ```
5. Optional: `gh release create vX.Y.Z --notes-from-tag`, or paste this version's section as the release notes.
