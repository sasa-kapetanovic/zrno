#!/usr/bin/env bash
# Run ON THE PI as root, from the pocketops/ folder:
#   sudo AP_PSK='<password>' ./scripts/install.sh
set -euo pipefail
export PATH=$PATH:/usr/sbin:/sbin
cd "$(dirname "$0")/.."

[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }

AP_SSID=${AP_SSID:-PocketOps}

# 1. Access point profile (created once, never auto-connected by NetworkManager)
if ! nmcli -t -f NAME connection show | grep -qx pocketops-ap; then
  [[ ${#AP_PSK} -ge 8 ]] || { echo "set AP_PSK (min 8 chars)" >&2; exit 1; }
  nmcli connection add type wifi ifname wlan0 con-name pocketops-ap \
    ssid "$AP_SSID" \
    802-11-wireless.mode ap 802-11-wireless.band bg 802-11-wireless.channel 6 \
    wifi-sec.key-mgmt wpa-psk wifi-sec.psk "$AP_PSK" \
    wifi-sec.proto rsn wifi-sec.pairwise ccmp wifi-sec.group ccmp \
    wifi-sec.pmf disable \
    ipv4.method shared ipv4.addresses 10.42.0.1/24 \
    ipv6.method disabled connection.autoconnect no >/dev/null
  echo "created AP profile pocketops-ap (SSID $AP_SSID)"
else
  echo "AP profile pocketops-ap already exists, leaving it"
fi
# Pi Zero W (brcmfmac) can't do WPA3/SAE as AP; with PMF on, NetworkManager
# advertises WPA2/WPA3 transition mode and phones fail to connect.
nmcli connection modify pocketops-ap wifi-sec.pmf disable

# 2. Optional priorities of known networks (higher wins), e.g.
#    WIFI_PRIORITIES="HomeWifi=30 OfficeWifi=20 PhoneHotspot=10"
set_prio() { nmcli connection modify "$1" connection.autoconnect-priority "$2" 2>/dev/null \
               && echo "priority $2: $1" || echo "skip (not found): $1"; }
for kv in ${WIFI_PRIORITIES:-}; do
  set_prio "netplan-wlan0-${kv%=*}" "${kv##*=}"
done

# 3. Fallback service
install -m 755 scripts/wifi-fallback.sh /usr/local/sbin/pocketops-wifi
install -m 644 systemd/pocketops-wifi.service /etc/systemd/system/
systemctl daemon-reload
systemctl enable pocketops-wifi
systemctl restart pocketops-wifi
echo "pocketops-wifi service installed and running"
