#!/usr/bin/env bash
# Regenerate PocketNet's MAC vendor table (pocketops/dashboard/pocketnet/oui.txt.gz).
#
# Source: Wireshark's "manuf" file, built from the public IEEE registry
# (the IEEE site itself rejects scripted downloads). Only 24-bit (MA-L)
# prefixes are kept, as "AABBCC<TAB>Vendor", with legal suffixes trimmed.
# Run it now and then (the data changes weekly; please don't hammer the URL).
set -euo pipefail

out=$(git rev-parse --show-toplevel)/pocketops/dashboard/pocketnet/oui.txt.gz
url=https://www.wireshark.org/download/automated/data/manuf.gz

curl -fsSL "$url" | gunzip | awk -F'\t' '
  {
    k = $1; gsub(/ /, "", k)
    if (k !~ /^[0-9A-F][0-9A-F]:[0-9A-F][0-9A-F]:[0-9A-F][0-9A-F]$/) next
    gsub(":", "", k)
    n = ($3 != "") ? $3 : $2
    gsub(/[[:space:]]+$/, "", n)
    # drop legal/company suffixes: "Apple, Inc." -> "Apple"
    while (sub(/[ ,.]+(Inc|INC|inc|Incorporated|INCORPORATED|Ltd|LTD|Limited|LIMITED|Co|CO|Corp|CORP|Corporation|CORPORATION|Company|COMPANY|GmbH|AG|SA|S\.A|SAS|BV|B\.V|AB|Oy|Corporate|CORPORATE|LLC|Llc|PLC|Pte|Pty|KG|SRL|S\.r\.l|SpA|NV|ASA|A\/S|AS|Technology|Technologies|TECHNOLOGY|Electronics|International|Holdings|Group)[.,]*$/, "", n)) {}
    if (length(n) > 32) { n = substr(n, 1, 32); sub(/[ ,.(-]+[^ ]*$/, "", n) } # cut at a word
    print k "\t" n
  }' | gzip -9n > "$out"

echo "wrote $out ($(gunzip -c "$out" | wc -l) prefixes, $(du -h "$out" | cut -f1))"
