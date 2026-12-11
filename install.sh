#!/usr/bin/env bash
# Install or update Panel as a systemd service on Linux (amd64/arm64):
#   curl -fsSL https://raw.githubusercontent.com/Pma10/Panel/main/install.sh | sudo bash
# Pin a version with PANEL_VERSION=vX.Y.Z. The release binary is checked
# against the release's SHA256SUMS by scripts/panelctl-linux.sh.
set -Eeuo pipefail
repo="Pma10/Panel"

[[ $EUID -eq 0 ]] || { echo "Run with sudo: curl -fsSL https://raw.githubusercontent.com/$repo/main/install.sh | sudo bash" >&2; exit 1; }
for command in curl tar sha256sum systemctl; do
  command -v "$command" >/dev/null || { echo "Missing: $command" >&2; exit 1; }
done

tag="${PANEL_VERSION:-}"
if [[ -z "$tag" ]]; then
  tag="$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | grep -m1 '"tag_name"' | sed -E 's/.*"tag_name": *"([^"]+)".*/\1/' || true)"
fi
[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "Could not determine the release to install." >&2; exit 1; }

# panelctl-linux.sh expects a repository layout (scripts/ and deploy/).
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/scripts" "$work/deploy"
raw="https://raw.githubusercontent.com/$repo/$tag"
curl -fsSL --proto '=https' "$raw/scripts/panelctl-linux.sh" -o "$work/scripts/panelctl-linux.sh"
curl -fsSL --proto '=https' "$raw/deploy/panel.service" -o "$work/deploy/panel.service"

action=install
if [[ -e /etc/systemd/system/panel.service || -e /etc/systemd/system/pconn.service ]]; then action=update; fi
echo "Panel $tag: $action"

# Piped from curl, stdin is this script, so only the installer reads the
# terminal (for the password prompt).
if [[ ! -t 0 ]] && (: </dev/tty) 2>/dev/null; then
  bash "$work/scripts/panelctl-linux.sh" "$action" "$tag" </dev/tty
else
  bash "$work/scripts/panelctl-linux.sh" "$action" "$tag"
fi

if [[ "$action" == install ]]; then
  cat <<'EOF'

Panel is running. Open http://127.0.0.1:4173 on this machine and sign in as "admin".
To open it from another computer, edit /etc/panel/panel.env:
  PANEL_BIND_HOST=0.0.0.0
  PANEL_PUBLIC_ORIGIN=http://<this server's address>:4173
then run: sudo systemctl restart panel
EOF
fi
