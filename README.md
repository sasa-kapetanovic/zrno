# zrno 🌱

*A grain-sized ops box on a Raspberry Pi Zero W.*

`zrno` (Serbian for *grain*) turns a $15 Pi Zero W into a little box that is
**always reachable** — at home, at the office or in the middle of nowhere —
and shows you what it's doing in a tiny web dashboard you can open on your phone.

Its first module is **PocketOps**:

- 📶 **Wi-Fi fallback** — joins the best known network; if none is around it
  starts its own access point (`PocketOps`, `10.42.0.1`) and keeps looking.
- 📊 **Dashboard** — live CPU, memory, temperature, network, services and logs,
  in a single ~12 MB Go binary with the UI embedded. Works offline.

Its second module is **PocketNet**:

- 🔎 **Devices** — press *Scan network* to see what's on the network the Pi is
  on: IP, MAC, maker, name (DHCP lease / mDNS / reverse DNS) and which common
  ports are open — named from what the port itself answers (AirPlay, OpenSSH,
  nginx, UPnP, …). On the access point that's simply "who is connected to my Pi".
- 🗂️ **Per-network history** — every network (home, office, hotspot, …) keeps
  its own device list, your names for devices, and a 30-day log of changes:
  new device, joined, left, new IP, port opened/closed.
- 🧰 **Tools** — ping, traceroute, DNS lookup (system resolver or any server)
  and HTTP check (redirects, timing per phase, TLS certificate), run from the
  Pi, plus an internet speed test. Tap a device's IP to ping it.

Its third module is **PocketDrop**:

- 📤 **Files between phone and laptop** — pick files on the phone, download
  them on the laptop (or the other way round), over the Pi's Wi-Fi. Works on
  the Pi's own access point with no internet at all.
- 📝 **Text and links** — paste on one device, open on the other.

> Infrastructure budget: 0 €. Cloud dependency: none.
> High availability: as long as the power bank lasts. 😄

| Overview | Network |
|---|---|
| ![Overview](pictures/overview.png) | ![Network](pictures/network.png) |
| **Services** | **Logs** |
| ![Services](pictures/services.png) | ![Logs](pictures/logs.png) |

*(Screenshots taken with the dashboard's privacy mode on — Wi-Fi names, IPs and MACs are masked.)*

---

## How the Wi-Fi fallback works

```
power on ──► look for known Wi-Fi (90 s)
                 │
       ┌─────────┴──────────┐
     found               not found
       │                    │
  client mode        own access point "PocketOps"
       │               10.42.0.1 (WPA2)
       │                    │
 lost for 2 min ──►   nobody connected for 5 min
   try known nets         ──► try known nets again
   or start AP                or stay AP
```

- Known networks are tried in **priority order** (e.g. home 30 › office 20 › phone hotspot 10).
- The AP **stays up while someone is connected**, so it never kicks you out mid-session.
- Status checks use `iw`/`ip` (~10 ms); `nmcli` only runs when actually switching networks.

## Dashboard

| | |
|---|---|
| Backend | Go, single static binary (`GOARM=6`), two dependencies (`godbus/dbus`, pure-Go SQLite `modernc.org/sqlite`) |
| Frontend | plain HTML/CSS/JS embedded with `go:embed`, no CDN — works on the AP with no internet |
| Live data | Server-Sent Events every 2 s, 30 min history in a RAM ring buffer |
| System data | `/proc`, `/sys`, and NetworkManager + systemd over **D-Bus** (no `nmcli`/`systemctl` spawning) |
| Security | login page with sessions (see below), writes only from the dashboard itself, runs as unprivileged `pocketops` user with systemd hardening |
| Extras | privacy mode for screenshots, responsive / phone-friendly, dark |

Measured on a Pi Zero W (1 GHz ARMv6, 427 MiB usable RAM):

| | |
|---|---|
| Dashboard memory | ~3–7 MiB |
| API response (network / services) | ~0.2 s |
| Whole Pi CPU with dashboard open | ~10 % |
| Wi-Fi fallback service | ~1.3 % CPU, < 1 MiB |

## PocketNet device scan

Runs as the same unprivileged user, no root and no raw sockets:

1. **Sweep** — one 1-byte UDP packet to every address of the Pi's own subnet;
   to send it the kernel must ARP for the address.
2. **Collect** — read the kernel's neighbour table over netlink; whoever
   answered the ARP is online (with its MAC).
3. **Identify** — maker from the MAC prefix (embedded IEEE table, streamed from
   a 330 KB gzip instead of kept in RAM; phones' random MACs are flagged), name
   from the AP's DHCP leases, avahi (mDNS) over D-Bus, or reverse DNS.
4. **Ports** (optional) — TCP connect to 20 common ports, 32 at a time, 0.8 s timeout.
5. **Banners** — each open port is asked once what it is: SSH/FTP greetings,
   the `Server:` header of one `HEAD /` on web ports (old TLS accepted, as
   printers speak it). Max 1.5 s and 64 printable characters; the raw text is
   stored, the friendly name (`AirTunes/…` → AirPlay) derived on read. FTP
   greetings often start with the device's own name, so port 21 only shows
   known names, and raw banners are hidden in privacy mode.

Guardrails: the target is always the Pi's own on-link subnet, capped at a /24
(you can't type in a target); scans only run on button press, one at a time,
with a 10 s cooldown. A /24 takes ~5–10 s; the port check adds ~1 s per few devices.
"Online" means it answered ARP within the last ~30 s (the kernel's cache).

## PocketNet tools

Ping, traceroute, DNS lookup and HTTP check — one host or URL per run, one run
at a time, capped (20 pings, 30 hops, 5 redirects, 1 MiB read, 2 min).

Ping and traceroute need no root either: they use Linux **ping sockets**
(`SOCK_DGRAM` + `IPPROTO_ICMP`, allowed by `net.ipv4.ping_group_range`, which
Raspberry Pi OS opens to all groups). Traceroute sends the same echo requests
with a growing TTL; routers' *time exceeded* answers come back on the socket's
error queue (`IP_RECVERR`) with the router's address. No raw sockets, no setuid
`ping`. (Many desktops keep ping sockets off, so those tests skip there; they
run in Docker and on the Pi.)

**Speed** measures latency, jitter, download and upload against Cloudflare's
public speed test (`speed.cloudflare.com`, no account). Files grow from 100 kB
to 25 MB until one transfer lasts 1.5 s, so a test takes ~10–20 s and about
10–60 MB of data, and it only runs when you press Run. The result is all bytes
over all time of the transfers of 1 MB or more. A Pi Zero W tops out around
25 Mbit/s (2.4 GHz Wi-Fi with one antenna, TLS on a slow CPU): the Pi's CPU load
is measured during the transfers, and above 85% the result says "limited by the
Pi", because the line is probably faster. Latency is accurate either way.

## PocketDrop

Files live in one folder on the Pi, `/var/lib/zrno/drop` (next to the
database, the only place the service may write). The folder is the truth:
no database, nothing expires, you delete files yourself.

- **Limits** — at most `POCKETDROP_QUOTA_MB` (default 5120) in the folder, and
  the SD card always keeps `POCKETDROP_RESERVE_MB` (default 1024) free. Both go
  in `/etc/pocketops/dashboard.env`. A file that doesn't fit is refused before
  a byte is sent.
- **Uploads stream to disk** under a hidden temp name and appear only when
  complete; a broken upload leaves nothing behind. Same name twice becomes
  `name (2).ext`, never an overwrite.
- **Memory** — the service is capped at 48 MB, and the kernel counts cached
  file pages against that cap. Transfers flush and drop the cache as they go
  (`sync_file_range` + `fadvise`), so a 200 MB file peaks at ~13 MB instead
  of filling the cap. Speed on the Pi Zero W: ~4 MB/s each way.
- **Safety** — downloads are always attachments with a sandbox CSP, so an
  uploaded HTML file can never run inside the dashboard. Only JPEG/PNG/GIF/WebP
  show inline (thumbnails). Text is shown as text, never as HTML.

Every request that changes something — in any module — must come from the
dashboard page itself (`X-Zrno` header, not cross-site); the core enforces it.

## Storage

One SQLite database for the whole box, `/var/lib/zrno/zrno.db` (systemd
`StateDirectory`, the only writable path for the service). The core
(`dashboard/store`) opens it and runs each module's migrations; modules
own their tables (`net_*` for PocketNet).

It's written to move to **PostgreSQL** later (central server that many boxes
report to), so the SQL stays portable:

- queries use `?` placeholders — the store rebinds them to `$1…` for Postgres
- IDs are text UUIDs, unique across boxes: random time-ordered UUIDv7 for
  events (scans), deterministic hashes for real-world things (a network =
  router MAC + subnet, a device = network + MAC), so two boxes that see the
  same network produce the same ids and their data merges
- time is `INTEGER` unix seconds, booleans `INTEGER` 0/1, `STRICT` tables
- upserts via `INSERT … ON CONFLICT … DO UPDATE`; no JSON/date SQL functions
- only the migrations are per dialect

This is tested, not just intended: `make test-pg` starts a throwaway
PostgreSQL 17 in Docker (localhost only, removed afterwards) and runs the
storage tests — core plus PocketNet's scan history — on both SQLite and
PostgreSQL. Tests use `store/storetest`, so the PostgreSQL driver is only
linked into tests, never into the box binary.

A network is recognised by its **router's MAC + subnet** (on its own access
point the Pi itself is the router), so the same Wi-Fi name in two places is two
networks. Scans and events older than `POCKETNET_KEEP_DAYS` (default 30) are
deleted after each scan; devices and their names are kept.

## Modules

The dashboard is a small **core** plus modules. The core does login, security
headers, the database and the UI shell: the header (box name, Wi-Fi mode,
privacy mode) and one tab per module. Everything else is a module:

| id    | module    | what it does |
|-------|-----------|--------------|
| `ops` | PocketOps | Overview (live CPU, memory, temperature, traffic), Network, Services, Logs |
| `net` | PocketNet | Devices on the Pi's network, Tools (ping, traceroute, DNS, HTTP, speed) |
| `drop` | PocketDrop | Files and text between phone and laptop, through the Pi |

Modules are compiled in and switched on/off in the dashboard: **⚙ Settings** at
the top right → Modules. The choice is kept in the database, and the dashboard
restarts itself to apply it (~5 s; you stay logged in). A module that is off
costs nothing: no routes, no background work, no tables; its data (PocketNet's
history, PocketDrop's files) is kept for when it comes back. Every change is in
the action log. `POCKETOPS_MODULES` (in `/etc/pocketops/dashboard.env`) or
`-modules` sets which modules may run at all: `all` (default), `none`, or a
list like `ops,drop`; a module left out there shows as "off in the config file"
and can't be switched on from the dashboard. Each one implements a small Go interface
(`modules.go`: id, title, routes under `/api/<id>/`, embedded UI files served
at `/m/<id>/`), and its `tab.js` fills its tab and registers with the core UI
through `window.zrno` (shared helpers: privacy masking, formatting, fetch).
Links are `#<id>` or `#<id>/<view>`, e.g. `#ops/logs` or `#net`.

## Repository layout

```
flash.sh                     write Raspberry Pi OS to a microSD + preconfigure it (cloud-init)
pocketops/
├── Makefile                 build (cross-compile) / deploy / logs
├── dashboard/               Go web dashboard: zrno core + modules
│   ├── main.go, modules.go  zrno core: server, login, module registry
│   ├── web/                 core UI shell (header, tabs, privacy mode)
│   ├── box/                 the Pi itself: hostname, Wi-Fi state (D-Bus)
│   ├── store/               storage core (SQLite now, PostgreSQL-ready)
│   ├── ops/                 PocketOps module (metrics, network, services, logs)
│   ├── pocketnet/           PocketNet module (device scan, tools)
│   └── drop/                PocketDrop module (file sharing)
├── polkit/50-zrno.rules     the only privileges the dashboard has (restart, Wi-Fi)
├── scripts/
│   ├── wifi-fallback.sh     the Smart AP logic
│   ├── install.sh           one-time setup on the Pi: AP profile, priorities, fallback service
│   └── install-dashboard.sh dashboard install (run by `make deploy`)
└── systemd/                 service units
tools/gen-oui.sh             refresh PocketNet's MAC vendor table
pictures/                    screenshots
```

## Getting started

### 1. Flash the card (on a Linux laptop)

Download Raspberry Pi OS Lite (32-bit) into `image/` (and update `IMG=` in the
script), and list your Wi-Fi networks in `wifi.conf` — one per line,
`SSID<TAB>password` (this file is git-ignored):

```bash
sudo ./flash.sh /dev/sdX      # double-check the device with lsblk!
# SSH key: id_*.pub next to the script, else ~/.ssh/id_*.pub, or PUBKEY=/path/key.pub
```

It sets hostname, user, SSH-key-only login, timezone, Wi-Fi country and
networks via cloud-init, and refuses to touch non-removable or >256 GB disks.
Edit the variables at the top of the script for your own hostname/user.

### 2. First boot

Card in the Pi, power into the **PWR** port, wait ~5 min, then:

```bash
ssh <user>@<hostname>.local
```

### 3. Install the Wi-Fi fallback

```bash
scp -r pocketops/scripts pocketops/systemd <pi>:~/pocketops/
ssh <pi> "cd ~/pocketops && sudo AP_PSK='<ap-password>' WIFI_PRIORITIES='Home=30 Office=20 Hotspot=10' ./scripts/install.sh"
```

### 4. Deploy the dashboard

```bash
cd pocketops
make deploy PI=<ssh-host> DASH_PSK='<dashboard-password>'   # first time
make deploy PI=<ssh-host>                                    # updates
```

Open `http://<hostname>.local:8080` (or `http://10.42.0.1:8080` when on the AP)
and log in with `POCKETOPS_USER` / `POCKETOPS_PASSWORD` from
`/etc/pocketops/dashboard.env` (the password is the `DASH_PSK` you deployed with).

### Login

- **Sessions, not the browser popup** — the login page sets a random 32-byte
  token in an HttpOnly, SameSite=Lax cookie. The database keeps only its
  SHA-256, so a copy of `zrno.db` can't be used to log in. Sessions survive
  restarts, end after 30 days unused (180 days at most), and "last used" is
  written at most once an hour to spare the SD card.
- **Account menu** (top right): log out, or log out every other device.
- **Guessing is slow** — 5 wrong passwords lock that address for 1 minute,
  doubling up to 15; more than 30 misses a minute from anywhere pause all
  password checks for a minute. Logged-in sessions are never affected.
  Every login, logout and wrong password is in the service's journal.
- **Scripts** — `curl -u <user> …` (Basic auth) still works; the server just
  never asks for it, so browsers don't show their popup.
- Changing the password: edit `/etc/pocketops/dashboard.env` and restart the
  service. Every device is logged out (only a salted PBKDF2 fingerprint of
  the password is kept, to notice the change).

### Actions

PocketOps can **restart** the services it shows (Services view) and **add or
forget saved Wi-Fi networks** (Network view). The dashboard still runs as the
unprivileged `pocketops` user; a polkit rule
([`pocketops/polkit/50-zrno.rules`](pocketops/polkit/50-zrno.rules), installed
by `make deploy`) allows exactly this and nothing more:

| allowed | refused |
|---|---|
| `restart` of the 8 listed units | `stop`, `start`, `enable`, `mask`, any other unit, reboot |
| add / delete saved NetworkManager connections | everything else NetworkManager offers |

The dashboard itself refuses to forget the Pi's own access point or the network
it is connected to (either would cut it off). New networks are picked up by the
Wi-Fi fallback by priority. Every action, and every refused one, is in the
service's journal with who did it and from which address
(`journalctl -u pocketops-dashboard | grep action:`).

## Contributing / committing

Checks run automatically on every commit via [pre-commit](https://pre-commit.com)
(`.pre-commit-config.yaml`): whitespace/YAML hygiene, private-key and large-file
guards, **gitleaks** secret scanning, **shellcheck**, `gofmt` + `go vet`, and a
zrno-specific check (`tools/check-secrets.sh`) for private LAN IPs, hard-coded
passwords and a non-noreply author email.

```bash
pre-commit install            # once per clone
pre-commit run --all-files    # run everything manually
```

Put your own private words (Wi-Fi names, passwords, work domain) in a
git-ignored `.secret-patterns` file, one regex per line — the check blocks them too.

On GitHub, **Actions** (`.github/workflows/ci.yml`) runs the same checks on every
push and pull request (except the private-pattern check, which needs your local
`.secret-patterns`), then cross-compiles the dashboard for ARMv6 and attaches the
binary to the run as a downloadable artifact.

## Pi Zero gotchas we hit

- **Phones can't join the AP** — NetworkManager advertises WPA2/WPA3 transition
  mode, but the Zero W's Wi-Fi chip can't do WPA3 as an AP. Fix: `wifi-sec.pmf disable`.
- **No per-service memory** — the Pi firmware adds `cgroup_disable=memory` on
  512 MB boards. Fix: append `cgroup_enable=memory` to `/boot/firmware/cmdline.txt`.
- **Everything is slow to spawn** — one `nmcli` call costs ~0.5 s CPU on a Zero.
  Talk to D-Bus directly and read `/proc` / `/sys` instead.

## Roadmap

zrno grows as **one binary with modules**, not separate services: a shared core
(HTTP server, login, UI shell, privacy mode, database) plus `Pocket*` modules
that each add their own API routes and UI tab, and can be switched off in config.
That keeps the Pi Zero's 427 MiB of RAM and single core free.

```
zrno
├── core           # server, auth, UI shell, privacy  ✅ done
├── PocketOps      # system monitoring            ✅ done
├── PocketNet      # network scan + diagnostic tools  ✅ done
├── PocketDrop     # local file sharing             ✅ done
├── PocketDocs     # offline documentation
├── PocketRunner   # scheduled automation
└── PocketSensors  # hardware monitoring
```

1. [x] Wi-Fi fallback with own access point
2. [x] PocketOps — read-only dashboard
3. [x] **zrno core** — split the dashboard into core + PocketOps module
4. [x] **PocketNet** — device scan of the Pi's own subnet (ports, banners,
       per-network history) + ping, traceroute, DNS lookup, HTTP check,
       internet speed test
       *(scans: only the network the Pi is on; tools: one target per run)*
5. [x] **PocketDrop** — phone ⇄ Pi file sharing, works on the AP with no internet;
       upload limits, its own folder, writes guarded by the core
6. [x] **Login and actions** — proper login (sessions, log out, lockout);
       actions: restart services, add/forget Wi-Fi networks (narrow polkit rule)
7. [ ] **PocketSensors** — Bluetooth LE sensors first (built-in radio, no wiring),
       wired sensors later
8. [ ] **PocketRunner** — UI over systemd timers: what ran, when, with what result
9. [ ] **PocketDocs** — own notes/cheat sheets offline (big references → Kiwix)
10. [ ] Remote access via Tailscale

## License

TBD
