#!/usr/bin/env bash
# zrno secret check (run by pre-commit, see .pre-commit-config.yaml): block secrets and personal data from reaching the public repo.
#
# Enable once per clone:   pre-commit install
# Private extra patterns:  .secret-patterns (git-ignored, one regex per line,
#                          e.g. your Wi-Fi names, passwords, work domain)
# Bypass (only if sure):   git commit --no-verify
set -uo pipefail

red() { printf '\033[31m%s\033[0m\n' "$*"; }
fail=0
block() { red "✗ $*"; fail=1; }
indent() { while IFS= read -r l; do printf '    %s\n' "$l"; done <<<"$1"; }

# 1. Author email: must be the GitHub noreply address, never a work address
email=$(git config user.email || true)
if [[ $email != *@users.noreply.github.com ]]; then
  block "author email is '$email' — use your GitHub noreply address:"
  echo "    git config user.email '<id>+<login>@users.noreply.github.com'"
fi

# 2. Files that must never be committed (even if .gitignore is bypassed with -f)
mapfile -t staged < <(git diff --cached --name-only --diff-filter=ACMR)
for f in "${staged[@]}"; do
  case "$f" in
    wifi.conf|*/wifi.conf|*password*|*.env|id_*|*/id_*|*.pem|*.key|*.img|*.img.xz|.secret-patterns)
      block "forbidden file staged: $f" ;;
  esac
done

# 3. Content checks on the added lines only
added=$(git diff --cached -U0 --no-color --diff-filter=ACMR -- . \
          ':(exclude)tools/check-secrets.sh' | grep -E '^\+[^+]' || true)

check() {   # description, regex
  local hits
  hits=$(grep -nE -- "$2" <<<"$added" | head -3)
  [[ -n $hits ]] && { block "$1"; indent "$hits"; }
}
check "private key"              'BEGIN [A-Z ]*PRIVATE KEY'
check "SSH public key"           'ssh-(ed25519|rsa|ecdsa)[^ ]* AAAA'
check "private LAN IP (192.168.x / 172.16-31.x)" '\b(192\.168|172\.(1[6-9]|2[0-9]|3[01]))\.[0-9]{1,3}\.[0-9]{1,3}\b'
check "hard-coded password/psk"  "(password|passwd|psk)[\"']?[[:space:]]*[:=][[:space:]]*[\"'][^\"'<\$]{6,}"

# 4. Your private patterns (Wi-Fi names, work domain, real passwords ...)
root=$(git rev-parse --show-toplevel)
if [[ -f $root/.secret-patterns ]]; then
  while IFS= read -r pat; do
    [[ -z $pat || $pat == \#* ]] && continue
    hits=$(grep -niE -- "$pat" <<<"$added" | head -3)
    [[ -n $hits ]] && { block "private pattern matched (see .secret-patterns)"; indent "$hits"; }
  done < "$root/.secret-patterns"
  # also scan staged file names (screenshots etc.)
  for f in "${staged[@]}"; do
    while IFS= read -r pat; do
      [[ -z $pat || $pat == \#* ]] && continue
      grep -qiE -- "$pat" <<<"$f" && block "private pattern in file name: $f"
    done < "$root/.secret-patterns"
  done
else
  echo "note: no .secret-patterns file — only generic checks ran"
fi

if (( fail )); then
  echo
  red "Commit blocked. Fix the above, or use 'git commit --no-verify' if it's a false alarm."
  exit 1
fi
echo "✓ pre-commit: no secrets found"
