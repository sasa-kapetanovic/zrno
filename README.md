# zrno 🌱

*A grain-sized ops box on a Raspberry Pi Zero W.*

`zrno` (Serbian for *grain*) turns a $15 Pi Zero W into a little box that is
**always reachable** — at home, at the office or in the middle of nowhere —
and shows you what it's doing in a tiny web dashboard you can open on your phone.

Its first module is **PocketOps**:

- 📶 **Wi-Fi fallback** — joins the best known network; if none is around it
  starts its own access point (`PocketOps`, `10.42.0.1`) and keeps looking.
- 📊 **Dashboard** — live CPU, memory, temperature, network, services and logs,
  in a single ~6 MB Go binary with the UI embedded. Works offline.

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
| Backend | Go, single static binary (`GOARM=6`), one dependency (`godbus/dbus`) |
| Frontend | plain HTML/CSS/JS embedded with `go:embed`, no CDN — works on the AP with no internet |
| Live data | Server-Sent Events every 2 s, 30 min history in a RAM ring buffer |
| System data | `/proc`, `/sys`, and NetworkManager + systemd over **D-Bus** (no `nmcli`/`systemctl` spawning) |
| Security | HTTP basic auth, read-only, runs as unprivileged `pocketops` user with systemd hardening |
| Extras | privacy mode for screenshots, responsive / phone-friendly, dark |

Measured on a Pi Zero W (1 GHz ARMv6, 427 MiB usable RAM):

| | |
|---|---|
| Dashboard memory | ~3–7 MiB |
| API response (network / services) | ~0.2 s |
| Whole Pi CPU with dashboard open | ~10 % |
| Wi-Fi fallback service | ~1.3 % CPU, < 1 MiB |

## Repository layout

```
flash.sh                     write Raspberry Pi OS to a microSD + preconfigure it (cloud-init)
pocketops/
├── Makefile                 build (cross-compile) / deploy / logs
├── dashboard/               Go web dashboard (UI in dashboard/web)
├── scripts/
│   ├── wifi-fallback.sh     the Smart AP logic
│   ├── install.sh           one-time setup on the Pi: AP profile, priorities, fallback service
│   └── install-dashboard.sh dashboard install (run by `make deploy`)
└── systemd/                 service units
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

Open `http://<hostname>.local:8080` (or `http://10.42.0.1:8080` when on the AP).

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
(HTTP server, login, UI shell, privacy mode, live updates) plus `Pocket*` modules
that each add their own API routes and UI tab, and can be switched off in config.
That keeps the Pi Zero's 427 MiB of RAM and single core free.

```
zrno
├── core           # server, auth, UI shell, SSE
├── PocketOps      # system monitoring            ✅ done
├── PocketNet      # network diagnostic tools
├── PocketDrop     # local file sharing
├── PocketDocs     # offline documentation
├── PocketRunner   # scheduled automation
└── PocketSensors  # hardware monitoring
```

1. [x] Wi-Fi fallback with own access point
2. [x] PocketOps — read-only dashboard
3. [ ] **zrno core** — split the dashboard into core + PocketOps module
4. [ ] **PocketNet** — ping, DNS lookup, traceroute, port/HTTP check
       *(no network scanning on networks you don't own)*
5. [ ] **PocketDrop** — phone ⇄ Pi file sharing, works on the AP with no internet;
       first module that writes, so it comes with proper login and actions
       (add Wi-Fi networks, restart services), upload limits and its own folder
6. [ ] **PocketSensors** — Bluetooth LE sensors first (built-in radio, no wiring),
       wired sensors later
7. [ ] **PocketRunner** — UI over systemd timers: what ran, when, with what result
8. [ ] **PocketDocs** — own notes/cheat sheets offline (big references → Kiwix)
9. [ ] Remote access via Tailscale

## License

TBD
