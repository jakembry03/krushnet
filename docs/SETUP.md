# Setting up krushnet

This guide takes a spare PC running Ubuntu Server or Debian to a working filter for the whole house. Plan on about an hour. Do it at a time when a short internet hiccup won't matter.

**Before you start:** tell the people in your house that the network is filtered and that the sites each device looks up are logged for 30 days.

---

## 1. Give the server a fixed IP address

krushnet will be the network's DNS and DHCP server, so its address must never change.

1. Log in to your ISP router and note:
   - the router's IP (usually `192.168.1.1` or `192.168.0.1`)
   - the DHCP range it hands out (for example `.2`–`.254`)
2. Pick an address for the server **outside** the range krushnet will hand out, for example `192.168.1.2`.
3. Find the LAN interface name with `ip -br link` (for example `eth0` or `enp3s0`).
4. Set the static address. On Ubuntu, edit `/etc/netplan/01-netcfg.yaml`. Replace the interface name and addresses with yours:

   ```yaml
   network:
     version: 2
     ethernets:
       enp3s0:
         dhcp4: false
         addresses: [192.168.1.2/24]
         routes:
           - to: default
             via: 192.168.1.1
         nameservers:
           addresses: [1.1.1.1, 9.9.9.9]
   ```

   Then run `sudo netplan apply`. Use wired Ethernet for the server, not Wi-Fi.

## 2. Free port 53

Ubuntu's `systemd-resolved` occupies port 53. Turn off its stub listener:

```bash
sudo sed -i 's/^#\?DNSStubListener=.*/DNSStubListener=no/' /etc/systemd/resolved.conf
sudo ln -sf /run/systemd/resolve/resolv.conf /etc/resolv.conf
sudo systemctl restart systemd-resolved
sudo ss -lunp | grep ':53 '   # should print nothing
```

## 3. Install Docker and Tailscale

```bash
curl -fsSL https://get.docker.com | sudo sh
curl -fsSL https://tailscale.com/install.sh | sh
sudo tailscale up --accept-dns=false
```

`--accept-dns=false` keeps the server's own name lookups simple. Install the Tailscale app on your phone and sign in with the same account; that's how you'll reach the dashboard away from home.

## 4. Configure and start krushnet

```bash
git clone <your repo> krushnet && cd krushnet/deploy
cp ../config.example.yaml config.yaml
nano config.yaml        # set timezone; leave dhcp.enabled: false for now
nano docker-compose.yml # set TZ to the same timezone
sudo docker compose up -d --build
sudo docker compose logs -f   # look for "dns server listening" and "dashboard listening"
```

Open `http://192.168.1.2:8080` from a computer on the LAN and create the admin account. Use a strong password: it protects everyone's browsing history.

## 5. Test with one device

Before changing anything for the whole house, point one laptop's DNS at the server by hand (network settings → DNS → `192.168.1.2`), then:

```bash
dig @192.168.1.2 example.com          # resolves
dig @192.168.1.2 use-application-dns.net   # NXDOMAIN (bypass guard)
```

In the dashboard:
1. Watch **Live** fill up as you browse.
2. Add a rule blocking some site, and confirm the laptop can no longer load it.
3. Delete the rule.

## 6. Write down the rollback before cutting over

If anything goes wrong after step 7, these two steps restore the network exactly as it was:

1. Log in to the ISP router and **turn its DHCP server back on**.
2. On the server, run `cd krushnet/deploy && sudo docker compose down`.

Devices that already have a krushnet lease keep using it until it expires. To fix one sooner, toggle its Wi-Fi off and on.

Print this, or keep it on your phone. The router's admin page is reachable by IP even if DNS is broken.

## 7. Cut over: krushnet takes over DHCP

1. In `deploy/config.yaml`, fill in the `dhcp:` section and set `enabled: true`:
   - `interface`, `server_ip`, `gateway`, `netmask`
   - a `range_start`–`range_end` that doesn't include the server's own address or any device with a manually set IP
2. Do these two steps back to back:
   - In the ISP router, **turn off its DHCP server**.
   - On the server, run `sudo docker compose up -d`.
3. Reconnect a phone to Wi-Fi. In its Wi-Fi details, check:
   - its IP is in krushnet's range
   - its router is the ISP router
   - its DNS is `192.168.1.2`

   You can also watch **Devices → DHCP leases** in the dashboard.

Other devices move over as their old leases expire (usually within a day). Restart them to hurry it along.

### If your ISP router can't turn off DHCP

Some ISP routers lock this setting. In order of preference:
- **The router lets you change the DNS server it hands out.** Set it to `192.168.1.2` and leave krushnet's DHCP off. You lose MAC-based device names; devices show up by IP.
- **Put the router in bridge/modem mode** and use your own router. Set its DHCP DNS to krushnet, or turn its DHCP off and use krushnet's.
- **Set DNS by hand on the devices you care about.** This is easy for anyone to undo.

## 8. Things to check after cut-over

- **IPv6.** Many ISP routers advertise their own IPv6 DNS servers to devices. Devices that use them skip krushnet entirely. If **Live** stays quiet for a device that is clearly online, you have three options:
  - Set the router's advertised IPv6 DNS to the server's `fd00:` address. This is the best fix, if the router allows it.
  - Set it to none.
  - Turn off IPv6 on the router's LAN side.

  If the server runs `ufw`, IPv6 DNS needs its own rule, for example `sudo ufw allow from fd00:xxxx:xxxx:xxxx::/64 to any port 53`. An IPv4 rule like `192.168.1.0/24` doesn't cover it. krushnet matches a device's IPv6 addresses to its IPv4 one through the server's neighbor table, so they show up as one device.
- **Private Wi-Fi addresses.** iPhones and Android phones use a random MAC address per network. This makes one phone appear as a new device, and it can do that again later. On family phones, open Wi-Fi settings for your home network and turn off **Private Wi-Fi Address** / **Use randomized MAC**. If duplicates appear anyway, use **Devices → Edit → Merge into another device**.
- **Name your devices and make groups.** Devices get their hostname automatically, from krushnet's DHCP or, before cut-over, from your router (`dns.lan_resolver`). To give one a friendlier name, open Devices → Edit. Then go to Groups. Rules are easiest to manage per group (Kids, Adults, Guests).
- **Turn on notifications.** Go to Settings → Notifications, then use **Send test** on each channel.

## 9. Reaching the dashboard remotely

With Tailscale on the server and your phone, open `http://<server's Tailscale IP>:8080` (shown by `tailscale ip -4`) from anywhere. Nothing is exposed to the internet and no router ports are forwarded.

Optional HTTPS: run `sudo tailscale serve --bg 8080` and use the `https://<machine>.<tailnet>.ts.net` address it prints. Then set `http.secure_cookie: true` in `config.yaml` and restart.

## 10. Backups and updates

- **Backups.** Everything lives in `deploy/data/krushnet.db`. Back up that file; copying it while krushnet is stopped is safest.
- **Updates.** Run `git pull && sudo docker compose up -d --build`. The database migrates itself.

## Troubleshooting

| Symptom | Check |
|---|---|
| `bind: address already in use` on :53 | Step 2; `sudo ss -lunp \| grep :53` |
| `dhcp listen on …` error | `interface` in config.yaml matches `ip -br link` |
| Devices get no IP | The ISP router's DHCP is off, and only one DHCP server is running; krushnet logs show the lease activity |
| Red "Upstream DNS is unreachable" banner | The server's own internet connection; the upstream entries in config.yaml |
| `something.lan` doesn't resolve on a filtered device | krushnet sends local names to `dns.lan_resolver` (the router by default). Check that the logs show "LAN resolver … server=" with your router's IP. If the router uses a domain other than `.lan`, add it to `dns.local_domains`. |
| A device never shows up in Live | It uses its own DNS (VPN, IPv6 DNS, hard-coded DoH); see step 8 |
