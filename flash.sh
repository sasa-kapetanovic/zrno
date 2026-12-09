#!/usr/bin/env bash
# Flash Raspberry Pi OS Lite (32-bit, Trixie) to a microSD for a Pi Zero W
# and pre-configure it via cloud-init (hostname, user, SSH key, Wi-Fi, timezone).
#
# Usage:  sudo ./flash.sh /dev/sdX
set -euo pipefail

HOSTNAME_=kapa-pi-zero
USER_=kapa
TZ_=Europe/Belgrade
COUNTRY=RS
HERE="$(cd "$(dirname "$0")" && pwd)"
IMG="$HERE/image/2026-12-05-raspios-trixie-armhf-lite.img.xz"
# SSH public key: $PUBKEY, else id_*.pub next to this script, else the sudo user's ~/.ssh
USER_HOME=$(getent passwd "${SUDO_USER:-$USER}" | cut -d: -f6)
PUBKEY_FILE=${PUBKEY:-}
if [[ -z $PUBKEY_FILE ]]; then
  for f in "$HERE"/id_*.pub "$USER_HOME"/.ssh/id_*.pub; do
    [[ -f $f ]] && { PUBKEY_FILE=$f; break; }
  done
fi

die() { echo "ERROR: $*" >&2; exit 1; }

[[ $EUID -eq 0 ]] || die "run with sudo"
DEV="${1:-}"
[[ -b "$DEV" ]] || die "give the card device, e.g. /dev/sdc (see: lsblk)"
[[ -f "$IMG" ]] || die "image not found: $IMG"
[[ -f "$PUBKEY_FILE" ]] || die "no SSH public key found (set PUBKEY=/path/to/key.pub)"

name=$(basename "$DEV")
[[ "$(cat /sys/block/"$name"/removable 2>/dev/null)" == 1 ]] || die "$DEV is not a removable disk - refusing"
bytes=$(( $(cat /sys/block/"$name"/size) * 512 ))
(( bytes > 0 )) || die "$DEV has no media (card not detected)"
(( bytes < 256*1000**3 )) || die "$DEV is bigger than 256 GB - refusing, are you sure it's the SD card?"

WIFI_FILE="$HERE/wifi.conf"   # one network per line: SSID<TAB>password
[[ -s "$WIFI_FILE" ]] || die "no Wi-Fi networks in $WIFI_FILE"

lsblk -o NAME,SIZE,MODEL,FSTYPE,LABEL "$DEV"
echo
echo "Wi-Fi networks to configure:"; cut -f1 "$WIFI_FILE" | sed 's/^/  - /'
echo
read -rp "ALL DATA on $DEV ($((bytes/1000**3)) GB) will be erased. Type YES: " ok
[[ "$ok" == YES ]] || die "aborted"

# Unmount anything auto-mounted from the card
for p in $(lsblk -lnpo NAME "$DEV" | tail -n +2); do umount "$p" 2>/dev/null || true; done

echo ">> Writing image (takes a few minutes)..."
xz -dc "$IMG" | dd of="$DEV" bs=4M conv=fsync status=progress
sync
partprobe "$DEV" 2>/dev/null || blockdev --rereadpt "$DEV" || true
udevadm settle; sleep 2

BOOT=$(lsblk -lnpo NAME "$DEV" | sed -n 2p)
MNT=$(mktemp -d)
mount "$BOOT" "$MNT"

yq() { printf "'%s'" "${1//\'/\'\'}"; }   # YAML single-quote escape

echo ">> Writing cloud-init config..."
cat > "$MNT/user-data" <<EOF
#cloud-config
hostname: $HOSTNAME_
manage_etc_hosts: true
timezone: $TZ_
enable_ssh: true
ssh_pwauth: false
users:
  - name: $USER_
    groups: users,adm,dialout,audio,netdev,video,plugdev,cdrom,games,input,gpio,spi,i2c,render,sudo
    shell: /bin/bash
    lock_passwd: true
    sudo: ALL=(ALL) NOPASSWD:ALL
    ssh_authorized_keys:
      - $(cat "$PUBKEY_FILE")
runcmd:
  - [systemctl, enable, --now, ssh]
EOF

cat > "$MNT/network-config" <<EOF
network:
  version: 2
  wifis:
    renderer: NetworkManager
    wlan0:
      dhcp4: true
      optional: true
      regulatory-domain: "$COUNTRY"
      access-points:
EOF
while IFS=$'\t' read -r SSID PSK; do
  [[ -z "$SSID" || "$SSID" == \#* ]] && continue
  [[ ${#PSK} -ge 8 ]] || die "password for '$SSID' shorter than 8 chars"
  printf '        %s:\n          password: %s\n' "$(yq "$SSID")" "$(yq "$PSK")" >> "$MNT/network-config"
done < "$WIFI_FILE"
chmod 600 "$MNT/network-config"

touch "$MNT/ssh"   # legacy SSH enable flag, harmless
grep -q ieee80211_regdom "$MNT/cmdline.txt" || \
  sed -i "1 s/\$/ cfg80211.ieee80211_regdom=$COUNTRY/" "$MNT/cmdline.txt"
# Pi Zero firmware adds cgroup_disable=memory; re-enable per-service memory accounting
grep -q cgroup_enable=memory "$MNT/cmdline.txt" || \
  sed -i "1 s/\$/ cgroup_enable=memory/" "$MNT/cmdline.txt"

sync; umount "$MNT"; rmdir "$MNT"
eject "$DEV" 2>/dev/null || true
echo
echo ">> Done. Put the card in the Pi, power it via the PWR port, wait ~5 min, then:"
echo "   ssh $USER_@$HOSTNAME_.local"
