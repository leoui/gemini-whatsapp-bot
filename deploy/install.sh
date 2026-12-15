#!/usr/bin/env bash
# botkita / wabot — server installer for Ubuntu 22.04/24.04 (Oracle Cloud
# Always Free, Ampere A1 arm64 or AMD x86_64).
#
# Usage (on the server, from the folder containing this script + the binary):
#   sudo ./install.sh            # first install, asks for secrets
#   sudo ./install.sh --update   # replace the binary only, keep config
#
# What it does:
#   - dedicated system user "wabot", no shell, no home login
#   - binary in /usr/local/bin/wabot (root-owned, 0755)
#   - config in /etc/wabot/wabot.env (root:wabot 0640)
#   - secrets encrypted at rest with systemd-creds, readable only by the unit
#   - sandboxed systemd service (see wabot.service)
#   - cloudflared tunnel (no inbound port opened)
#   - automatic security updates, SSH password login disabled
set -euo pipefail
umask 077

die() { echo "ERROR: $*" >&2; exit 1; }
[[ $EUID -eq 0 ]] || die "run with sudo"
HERE="$(cd "$(dirname "$0")" && pwd)"
BIN="$HERE/wabot"
[[ -x "$BIN" ]] || die "binary $BIN not found (build with: make linux-arm64)"
case "$(uname -m)" in
  aarch64) want="aarch64" ;;
  x86_64)  want="x86-64" ;;
  *) die "unsupported architecture $(uname -m)" ;;
esac
command -v file >/dev/null || apt-get install -y -qq file >/dev/null
file "$BIN" | grep -q "$want" || die "binary does not match $(uname -m): use make linux-arm64 (Ampere) or make linux-amd64 (AMD)"

install_bin() {
  install -o root -g root -m 0755 "$BIN" /usr/local/bin/wabot.new
  mv /usr/local/bin/wabot.new /usr/local/bin/wabot
}

if [[ "${1:-}" == "--update" ]]; then
  install_bin
  install -o root -g root -m 0644 "$HERE/wabot.service" /etc/systemd/system/wabot.service
  systemctl daemon-reload
  systemctl restart wabot
  sleep 4
  if systemctl is-active --quiet wabot; then echo "wabot: running"; else journalctl -u wabot -n 15 --no-pager -o cat; exit 1; fi
  exit 0
fi

echo "== 1/6 System packages & automatic security updates"
export DEBIAN_FRONTEND=noninteractive
# A cloudflared source left by an earlier failed run must not break apt.
if [[ -f /etc/apt/sources.list.d/cloudflared.list ]] && ! grep -q cloudflare-public-v2 /etc/apt/sources.list.d/cloudflared.list; then
  rm -f /etc/apt/sources.list.d/cloudflared.list /usr/share/keyrings/cloudflare-main.gpg
fi
apt-get update -qq
apt-get install -y -qq unattended-upgrades curl ca-certificates file openssl gnupg >/dev/null
dpkg-reconfigure -f noninteractive unattended-upgrades

echo "== 2/6 SSH hardening (keys only)"
cat >/etc/ssh/sshd_config.d/60-botkita.conf <<'EOF'
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin no
X11Forwarding no
MaxAuthTries 3
EOF
mkdir -p /run/sshd
if sshd -t; then
  systemctl reload ssh 2>/dev/null || systemctl reload sshd 2>/dev/null || true
else
  rm -f /etc/ssh/sshd_config.d/60-botkita.conf
  echo "  sshd config test failed; hardening file removed, SSH left unchanged"
fi

echo "== 3/6 User, directories, binary"
id wabot >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin wabot
install -d -o root -g wabot -m 0750 /etc/wabot
install -d -o root -g root -m 0700 /etc/wabot/creds
install_bin

echo "== 4/6 Secrets (stored encrypted with systemd-creds; input is hidden)"
CREDS=()
put_secret() { # name prompt required
  local name="$1" prompt="$2" required="$3" val=""
  if [[ -f "/etc/wabot/creds/$name.cred" ]]; then echo "  $name: already set (kept)"; CREDS+=("$name"); return; fi
  read -r -s -p "  $prompt: " val; echo
  if [[ -z "$val" ]]; then
    if [[ "$required" == yes ]]; then die "$name is required"; fi
    return 0
  fi
  printf '%s' "$val" | systemd-creds encrypt --name="$name" - "/etc/wabot/creds/$name.cred"
  CREDS+=("$name")
}
put_secret gemini        "GEMINI_API_KEY (several keys: separate with commas)" yes
put_secret groq          "GROQ_API_KEY (optional, Enter to skip)" no
put_secret claude        "CLAUDE_API_KEY (optional, Enter to skip)" no
put_secret cf_ai         "CF_AI_TOKEN (Cloudflare API token, Workers AI only; optional, Enter to skip)" no
put_secret google_client_id     "GOOGLE_CLIENT_ID (optional, Enter to skip)" no
put_secret google_client_secret "GOOGLE_CLIENT_SECRET (optional, Enter to skip)" no
put_secret google_refresh       "GOOGLE_REFRESH_TOKEN (optional, Enter to skip)" no

gen_secret() { # name: random 32-byte hex, shown once for the operator
  local name="$1"
  if [[ -f "/etc/wabot/creds/$name.cred" ]]; then CREDS+=("$name"); return; fi
  local v; v="$(openssl rand -hex 32)"
  printf '%s' "$v" | systemd-creds encrypt --name="$name" - "/etc/wabot/creds/$name.cred"
  CREDS+=("$name")
  if [[ "$name" == status_token ]]; then echo "  >>> ADMIN TOKEN (save it in your password manager, shown once): $v"; fi
  if [[ "$name" == memory_key ]]; then echo "  >>> MEMORY/BACKUP KEY (save it; needed to read backups): $v"; fi
  return 0
}
gen_secret status_token
gen_secret memory_key

# Tunnel token: asked here with the other secrets and validated, so it cannot
# end up in the wrong prompt. It is handed to cloudflared and not stored by us.
TT=""
if ! systemctl is-active --quiet cloudflared 2>/dev/null; then
  read -r -s -p "  CLOUDFLARE TUNNEL TOKEN (starts with eyJ; Enter to skip): " TT; echo
  if [[ -n "$TT" ]] && ! printf '%s' "$TT" | base64 -d 2>/dev/null | grep -q '"t"'; then
    die "that does not look like a Cloudflare tunnel token"
  fi
fi

declare -A ENVNAME=([gemini]=GEMINI_API_KEY [groq]=GROQ_API_KEY [claude]=CLAUDE_API_KEY [cf_ai]=CF_AI_TOKEN
  [google_client_id]=GOOGLE_CLIENT_ID [google_client_secret]=GOOGLE_CLIENT_SECRET [google_refresh]=GOOGLE_REFRESH_TOKEN
  [status_token]=STATUS_TOKEN [memory_key]=MEMORY_KEY)

echo "== 5/6 Config + service"
if [[ ! -f /etc/wabot/wabot.env ]]; then
  read -r -p "  OWNER_NUMBERS (YOUR personal WhatsApp number, country code, no +, e.g. 6281234567890): " OWNER
  OWNER="${OWNER//[^0-9]/}"
  [[ "$OWNER" =~ ^[1-9][0-9]{6,14}$ ]] || die "invalid number"
  read -r -p "  ADMIN_ALLOWED_IPS [108.61.75.9]: " IPS; IPS="${IPS:-108.61.75.9}"
  [[ "$IPS" =~ ^[0-9a-fA-F.:/,\ ]+$ ]] || die "ADMIN_ALLOWED_IPS must be IP addresses (did you paste the tunnel token here?)"
  cat >/etc/wabot/wabot.env <<EOF
OWNER_NUMBERS=$OWNER
ALLOWED_NUMBERS=
ALLOW_GROUPS=true
WABOT_DATA_DIR=/var/lib/wabot
STATUS_ADDR=127.0.0.1:3001
ADMIN_ORIGINS=https://botkita.pages.dev
ADMIN_ALLOWED_IPS=$IPS
GEMINI_MODEL=gemini-4-hydrogen
TZ=Asia/Jakarta
HUMAN_BEHAVIOR=true
LOG_LEVEL=info
EOF
  chown root:wabot /etc/wabot/wabot.env && chmod 0640 /etc/wabot/wabot.env
fi
install -o root -g root -m 0644 "$HERE/wabot.service" /etc/systemd/system/wabot.service
# Credentials drop-in generated from the secrets that exist.
mkdir -p /etc/systemd/system/wabot.service.d
{
  echo "[Service]"
  for c in "${CREDS[@]}"; do
    echo "LoadCredentialEncrypted=$c:/etc/wabot/creds/$c.cred"
    echo "Environment=${ENVNAME[$c]}_FILE=%d/$c"
  done
} >/etc/systemd/system/wabot.service.d/credentials.conf
chmod 0644 /etc/systemd/system/wabot.service.d/credentials.conf
systemctl daemon-reload
systemctl enable wabot >/dev/null 2>&1
systemctl restart wabot
sleep 4
if systemctl is-active --quiet wabot; then
  echo "  wabot: running"
else
  echo "  wabot: NOT running. Last log lines:"
  journalctl -u wabot -n 15 --no-pager -o cat || true
fi

echo "== 6/6 Cloudflare Tunnel"
if ! command -v cloudflared >/dev/null; then
  install -d -m 0755 /usr/share/keyrings
  # apt verifies signatures as the unprivileged _apt user: keyring and source
  # list must be world-readable (our umask is 077).
  curl -fsSL https://pkg.cloudflare.com/cloudflare-public-v2.gpg -o /usr/share/keyrings/cloudflare-public-v2.gpg
  chmod 0644 /usr/share/keyrings/cloudflare-public-v2.gpg
  echo "deb [signed-by=/usr/share/keyrings/cloudflare-public-v2.gpg] https://pkg.cloudflare.com/cloudflared any main" \
    >/etc/apt/sources.list.d/cloudflared.list
  chmod 0644 /etc/apt/sources.list.d/cloudflared.list
  if ! { apt-get update -qq && apt-get install -y -qq cloudflared >/dev/null; }; then
    echo "  cloudflared: package install FAILED (see apt output above)"
  fi
fi
if ! command -v cloudflared >/dev/null; then
  echo "  cloudflared: not installed, tunnel skipped"
elif systemctl is-active --quiet cloudflared; then
  echo "  cloudflared: already running"
elif [[ -z "$TT" ]]; then
  echo "  cloudflared: skipped (no token). Later: sudo cloudflared service install <TOKEN>"
elif cloudflared service install "$TT" >/dev/null 2>&1; then
  sleep 3
  systemctl is-active --quiet cloudflared && echo "  cloudflared: running" || echo "  cloudflared: installed but not running; see: journalctl -u cloudflared"
else
  echo "  cloudflared: install FAILED; see: journalctl -u cloudflared"
fi

cat <<'EOF'

Done.
  - Scan the WhatsApp QR:   https://botkita.pages.dev  (API URL https://botkita-api.leoui.me + admin token)
                            or: sudo journalctl -u wabot -f   (QR is also printed in the log)
  - Logs:                   sudo journalctl -u wabot -f
  - Update binary later:    sudo ./install.sh --update
EOF
