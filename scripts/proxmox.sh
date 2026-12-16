#!/usr/bin/env bash
# Run as root on Proxmox VE with a checkout of this repository.
set -Eeuo pipefail
cd "$(dirname "$0")/.."
[[ $EUID == 0 ]] || { echo "Run as root on Proxmox VE" >&2; exit 1; }
for tool in pct pvesh pveam pvesm git; do command -v "$tool" >/dev/null; done
: "${CTID:=$(pvesh get /cluster/nextid)}"
: "${STORAGE:=local-lvm}" "${TEMPLATE_STORAGE:=local}" "${BRIDGE:=vmbr0}"
: "${CT_HOSTNAME:=kb.local}"
# Avahi appends .local to the first label, even for a custom Proxmox FQDN.
mdns_label=${CT_HOSTNAME%%.*}
# Budget for the Go build and a small personal database.
: "${CORES:=2}" "${RAM_MB:=4096}" "${DISK_GB:=24}"
[[ $CTID =~ ^[1-9][0-9]+$ ]] || { echo "Invalid CTID" >&2; exit 1; }
if pct status "$CTID" &>/dev/null; then
    echo "CT $CTID already exists" >&2
    exit 1
fi
# Transfer committed history only, without host credentials or working files.
branch=$(git symbolic-ref --short HEAD)
origin=$(git remote get-url origin)
# Prefer anonymous HTTPS for GitHub unless the operator chooses SSH explicitly.
if [[ $origin == git@github.com:* ]]; then
    origin="https://github.com/${origin#git@github.com:}"
fi
origin=${KB_REPO_URL:-$origin}
case "$origin" in
    https://*@*) echo "Use a repository URL without credentials" >&2; exit 1 ;;
    https://*|git@*:*) ;;
    *) echo "Set KB_REPO_URL to an HTTPS or SSH Git remote" >&2; exit 1 ;;
esac
git cat-file -e HEAD:scripts/kb-update || { echo "Commit installation files first" >&2; exit 1; }
bundle=$(mktemp)
trap 'rm -f "$bundle"' EXIT
git bundle create "$bundle" "refs/heads/$branch"

pveam update
template=$(pveam available --section system | awk '$2 ~ /^debian-13-standard_.*_amd64.tar/ {print $2}' | sort -V | tail -1)
[[ -n $template ]] || { echo "Debian 13 template unavailable" >&2; exit 1; }
volume="$TEMPLATE_STORAGE:vztmpl/$template"
if [[ ! -f $(pvesm path "$volume") ]]; then
    pveam download "$TEMPLATE_STORAGE" "$template"
fi

echo "Creating Knowledge Base CT $CTID"
# Debian 13 systemd can fail at the CREDENTIALS step for getty without nesting.
pct create "$CTID" "$volume" --hostname "$CT_HOSTNAME" --unprivileged 1 --features nesting=1 \
    --onboot 1 --cores "$CORES" --memory "$RAM_MB" \
    --rootfs "$STORAGE:$DISK_GB" --net0 "name=eth0,bridge=$BRIDGE,ip=dhcp"
trap 'echo "Setup failed. CT $CTID retained for inspection (pct enter $CTID)." >&2' ERR
pct start "$CTID"
guest() { pct exec "$CTID" -- "$@"; }
# NP means an empty password. Console access must be restricted to trusted users.
guest passwd -d root
if ! guest passwd -S root | awk '$1 == "root" && $2 == "NP" { empty=1 } END { exit !empty }'; then
    echo "Could not verify an empty root password in CT $CTID" >&2
    exit 1
fi
pct push "$CTID" "$bundle" /tmp/kb.bundle
guest bash -c "$(cat <<'GUEST'
set -eu
export DEBIAN_FRONTEND=noninteractive
# Allow a minute for DHCP and DNS after first boot.
timeout 60 bash -c 'until getent hosts deb.debian.org >/dev/null; do sleep 2; done'
apt-get update
apt-get install -y avahi-daemon ca-certificates curl git openssh-client postgresql-17 xz-utils
# Use the short label regardless of how the guest hostname was initialized.
MDNS_LABEL="$3" perl -i -pe '
    next if s/^\[server\]$/[server]\nhost-name=$ENV{MDNS_LABEL}/;
    $_ = "" if /^#?host-name=/;
' /etc/avahi/avahi-daemon.conf
systemctl enable avahi-daemon.service
systemctl restart avahi-daemon.service
systemctl is-active --quiet avahi-daemon.service
systemctl enable --now postgresql
useradd --user-group --system --create-home --home-dir /var/lib/knowledge-base --shell /usr/sbin/nologin kb
install -d -o kb -g kb /var/lib/knowledge-base/markdown
# Keep secrets outside the export tree and the Git checkout.
install -d -m 0750 -g kb /etc/kb-mcp
if [[ ! -e /etc/kb-mcp/config.yaml ]]; then
    install -m 0640 -g kb /dev/null /etc/kb-mcp/config.yaml
    printf '%s\n' 'mcp_token: ""' > /etc/kb-mcp/config.yaml
fi
runuser -u postgres -- createuser kb
runuser -u postgres -- createdb --owner=kb kb_mcp

# Keep the database identity separate from Git and build credentials.
useradd --user-group --create-home --shell /bin/bash kbbuild
install -d -o kbbuild -g kbbuild /opt/knowledge-base
chown kbbuild:kbbuild /tmp/kb.bundle
cd /opt/knowledge-base
runuser -u kbbuild -- git clone --branch "$1" /tmp/kb.bundle .
runuser -u kbbuild -- git remote set-url origin "$2"
rm /tmp/kb.bundle
curl -fsSL https://mise.run -o /tmp/install-mise.sh
runuser -u kbbuild -- sh /tmp/install-mise.sh
rm /tmp/install-mise.sh
install -m 0644 scripts/kb-mcp.service /etc/systemd/system/
install -m 0755 scripts/kb-update /usr/local/bin/
systemctl daemon-reload
systemctl enable kb-mcp.service
/usr/local/bin/kb-update --local
GUEST
)" bash "$branch" "$origin" "$mdns_label"
echo "CT $CTID ready. MCP listens on all interfaces (0.0.0.0:2137)."
echo "MCP endpoint via mDNS: http://$mdns_label.local:2137/mcp"
echo "Test from a client on the same LAN: curl -fsS http://$mdns_label.local:2137/health/ready"
echo "WARNING: /mcp is open by default. Set mcp_token in /etc/kb-mcp/config.yaml and restart kb-mcp."
echo "Update with: pct exec $CTID -- /usr/local/bin/kb-update"
