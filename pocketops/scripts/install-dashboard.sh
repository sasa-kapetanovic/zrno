#!/usr/bin/env bash
# Run ON THE PI as root (normally via `make deploy` from the laptop).
# Expects the files in the current directory:
#   pocketops-dashboard  pocketops-dashboard.service  wifi-fallback.sh
#   50-zrno.rules (polkit: the few actions the dashboard may take)
# First install also needs DASH_PSK (dashboard login password).
set -euo pipefail
export PATH=$PATH:/usr/sbin:/sbin
[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }

# dedicated unprivileged user
id pocketops >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin pocketops

# login config (created once)
install -d -m 755 /etc/pocketops
if [[ ! -f /etc/pocketops/dashboard.env ]]; then
  [[ ${#DASH_PSK} -ge 8 ]] || { echo "first install: set DASH_PSK (min 8 chars)" >&2; exit 1; }
  umask 077
  printf 'POCKETOPS_ADDR=:8080\nPOCKETOPS_USER=kapa\nPOCKETOPS_PASSWORD=%s\n' "$DASH_PSK" > /etc/pocketops/dashboard.env
  echo "created /etc/pocketops/dashboard.env"
fi

install -m 755 pocketops-dashboard /usr/local/bin/pocketops-dashboard
install -m 644 pocketops-dashboard.service /etc/systemd/system/
install -m 755 wifi-fallback.sh /usr/local/sbin/pocketops-wifi
install -d /etc/polkit-1/rules.d
install -m 644 -o root -g root 50-zrno.rules /etc/polkit-1/rules.d/50-zrno.rules # polkit reloads rules by itself

systemctl daemon-reload
systemctl enable --quiet pocketops-dashboard
systemctl restart pocketops-dashboard pocketops-wifi
echo "deployed: $(systemctl is-active pocketops-dashboard) / wifi $(systemctl is-active pocketops-wifi)"
