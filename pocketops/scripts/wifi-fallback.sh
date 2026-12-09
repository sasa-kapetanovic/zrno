#!/usr/bin/env bash
# PocketOps Wi-Fi fallback ("Smart AP")
#
#   boot ──► wait for a known Wi-Fi ──► found:     client mode
#                                   └─► not found: start own AP (pocketops-ap)
#
#   client mode: Wi-Fi lost for LOST_WAIT s  ─► try known networks, else AP
#   AP mode:     no one connected AP_IDLE s  ─► try known networks, else AP again
#
# Tunables can be overridden in /etc/default/pocketops-wifi.
set -u

IFACE=${IFACE:-wlan0}
AP_CON=${AP_CON:-pocketops-ap}
BOOT_WAIT=${BOOT_WAIT:-90}    # s to wait for NetworkManager at boot
LOST_WAIT=${LOST_WAIT:-120}   # s without connection before falling back to AP
AP_IDLE=${AP_IDLE:-300}       # s of AP with no clients before rescanning
CHECK=${CHECK:-15}            # s between checks

export PATH=$PATH:/usr/sbin:/sbin
log() { echo "$*"; }          # stdout goes to journald

dev_field() { nmcli -g "$1" device show "$IFACE" 2>/dev/null; }

# Status checks ask the kernel via iw/ip (~10 ms) instead of nmcli (~0.5 s CPU
# each on a Pi Zero). nmcli is only used when we actually switch networks.
iface_type() { iw dev "$IFACE" info 2>/dev/null | awk '$1=="type"{print $2}'; }
has_ipv4()   { ip -4 -o addr show dev "$IFACE" 2>/dev/null | grep -q inet; }

client_connected() {
  [[ $(iface_type) == managed ]] && iw dev "$IFACE" link 2>/dev/null | grep -q '^Connected' && has_ipv4
}

ap_active()  { [[ $(iface_type) == AP ]]; }
ap_clients() { iw dev "$IFACE" station dump 2>/dev/null | grep -c '^Station'; }

# State for the dashboard (it runs unprivileged and can't query iw itself).
STATE_DIR=/run/pocketops
mkdir -p "$STATE_DIR" && chmod 755 "$STATE_DIR"
write_state() {   # mode clients
  printf '{"mode":"%s","clients":%d,"idle":%d,"lost":%d,"apIdle":%d,"lostWait":%d,"ts":%d}\n' \
    "$1" "${2:-0}" "${idle:-0}" "${lost:-0}" "$AP_IDLE" "$LOST_WAIT" "$(date +%s)" \
    > "$STATE_DIR/wifi.json.tmp" && mv "$STATE_DIR/wifi.json.tmp" "$STATE_DIR/wifi.json"
}

start_ap() {
  log "starting access point '$AP_CON'"
  if nmcli --wait 30 connection up "$AP_CON" >/dev/null; then
    log "AP up: SSID $(nmcli -g 802-11-wireless.ssid connection show "$AP_CON"), 10.42.0.1"
  else
    log "failed to start AP"
  fi
}

# Connect to the highest-priority known network that is currently visible.
try_known() {
  log "scanning for known networks"
  nmcli device wifi rescan ifname "$IFACE" >/dev/null 2>&1
  sleep 6
  local visible name ssid
  visible=$(nmcli -t -f SSID device wifi list ifname "$IFACE" --rescan no 2>/dev/null | sort -u)

  while IFS=: read -r prio name; do
    [[ $name == "$AP_CON" ]] && continue
    ssid=$(nmcli -g 802-11-wireless.ssid connection show "$name" 2>/dev/null)
    if grep -qxF -- "$ssid" <<<"$visible"; then
      log "found '$ssid' (priority $prio), connecting"
      if nmcli --wait 45 connection up "$name" >/dev/null 2>&1; then
        log "connected to '$ssid'"
        return 0
      fi
      log "could not connect to '$ssid'"
    fi
  done < <(nmcli -t -f AUTOCONNECT-PRIORITY,NAME,TYPE connection show \
             | awk -F: '$3=="802-11-wireless"{print $1":"$2}' | sort -t: -k1,1nr)

  log "no known network available"
  return 1
}

# --- boot -------------------------------------------------------------------
log "waiting up to ${BOOT_WAIT}s for a known Wi-Fi network"
for ((t = 0; t < BOOT_WAIT; t += 5)); do
  client_connected && break
  sleep 5
done
if client_connected; then
  log "client mode: $(dev_field GENERAL.CONNECTION)"
  write_state client
else
  start_ap
  write_state ap 0
fi

# --- main loop --------------------------------------------------------------
idle=0 lost=0
while sleep "$CHECK"; do
  if ap_active; then
    lost=0
    clients=$(ap_clients)
    write_state ap "$clients"
    if (( clients > 0 )); then
      idle=0
    else
      idle=$((idle + CHECK))
      if (( idle >= AP_IDLE )); then
        log "AP idle for ${idle}s, looking for known networks"
        nmcli --wait 15 connection down "$AP_CON" >/dev/null 2>&1
        try_known || start_ap
        idle=0
      fi
    fi
  elif client_connected; then
    idle=0 lost=0
    write_state client
  else
    lost=$((lost + CHECK))
    write_state searching
    if (( lost >= LOST_WAIT )); then
      log "no connection for ${lost}s"
      try_known || start_ap
      lost=0
    fi
  fi
done
