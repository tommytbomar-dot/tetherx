#!/bin/sh
# Make the TetherX system daemon start by itself at boot (before anyone logs in).
#
#   sudo sh scripts/enable-boot.sh
#   pkexec sh scripts/enable-boot.sh     (password pop-up instead of a terminal prompt)
#
# Does NOT stop or restart a running daemon: changes apply from the next boot (or the next
# `systemctl restart tetherx`). Safe to run more than once.
#
# 1. Gives the daemon's service account (tetherx) a copy of your ADB key, so the adb server it
#    starts at boot is one your phone already trusts (no "Allow USB debugging?" prompt, and no
#    unauthorized device when nobody is logged in yet).
# 2. Points the service's HOME at its state directory, where that key lives.
# 3. Copies your TetherX Pro license (if you have one) to the system service's config.
# 4. Enables the system service at boot and disables the per-user daemon, so the two never
#    start together and fight over the phone.
# 5. Installs/updates the PolicyKit rule (packaging/linux/49-tetherx.rules) that lets the
#    daemon keep the laptop awake ([power] keep_awake) and set DNS. polkitd reloads it itself.
# 6. Checks NetworkManager hotspot (AP-mode) connections for connection.autoconnect=no, which
#    stops the hotspot coming back after suspend. Prints the fix; --hotspot-autoconnect applies it.
#
# Options:
#   --hotspot-autoconnect   set connection.autoconnect yes on every AP-mode Wi-Fi connection
#   --socket-group          add the invoking user to group "tetherx" (CLI access to
#                           /run/tetherx/tetherx.sock; log out and back in afterwards)
set -eu

FIX_HOTSPOT=0
ADD_GROUP=0
for arg in "$@"; do
    case "$arg" in
        --hotspot-autoconnect) FIX_HOTSPOT=1 ;;
        --socket-group) ADD_GROUP=1 ;;
        -h|--help) sed -n '2,30p' "$0"; exit 0 ;;
        *) echo "Unknown option: $arg" >&2; exit 2 ;;
    esac
done
SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)

if [ "$(id -u)" -ne 0 ]; then
    echo "Run with sudo (sudo sh $0) or pkexec (pkexec sh $0)" >&2
    exit 1
fi
OWNER="${SUDO_USER:-}"
# pkexec (graphical password prompt) sets PKEXEC_UID instead of SUDO_USER.
if [ -z "$OWNER" ] && [ -n "${PKEXEC_UID:-}" ]; then
    OWNER=$(getent passwd "$PKEXEC_UID" | cut -d: -f1)
fi
if [ -z "$OWNER" ] || [ "$OWNER" = root ]; then
    echo "Run it with sudo or pkexec from your own account (so your ADB key can be found)." >&2
    exit 1
fi
OWNER_HOME=$(getent passwd "$OWNER" | cut -d: -f6)
KEY="$OWNER_HOME/.android/adbkey"
if [ ! -f "$KEY" ] || [ ! -f "$KEY.pub" ]; then
    echo "No ADB key at $KEY. Plug the phone in and run 'adb devices' once, allow it on the phone, then re-run." >&2
    exit 1
fi
if ! getent passwd tetherx >/dev/null; then
    echo "No 'tetherx' service account: install the TetherX system service first." >&2
    exit 1
fi

STATE=/var/lib/tetherx
install -d -o tetherx -g tetherx -m 0750 "$STATE"
install -d -o tetherx -g tetherx -m 0700 "$STATE/.android"
install -o tetherx -g tetherx -m 0600 "$KEY" "$STATE/.android/adbkey"
install -o tetherx -g tetherx -m 0644 "$KEY.pub" "$STATE/.android/adbkey.pub"

install -d -m 0755 /etc/systemd/system/tetherx.service.d
cat > /etc/systemd/system/tetherx.service.d/boot.conf <<EOF
# Written by tetherx scripts/enable-boot.sh
[Service]
Environment=HOME=$STATE
EOF

# Owner's Pro license (if any): the system daemon reads /etc/tetherx/license.key, not the copy in
# the owner's ~/.config, so Wireless Mode and failover stay unlocked for the system service too.
LIC="$OWNER_HOME/.config/tetherx/license.key"
if [ -f "$LIC" ]; then
    install -d -o tetherx -g tetherx -m 0755 /etc/tetherx
    install -o tetherx -g tetherx -m 0600 "$LIC" /etc/tetherx/license.key
    echo "Pro license copied for the system service."
fi

# PolicyKit rule: keep-awake inhibitor + DNS/NetworkManager for the tetherx user.
# Rewritten only when it differs, so re-running is a no-op.
POLKIT_SRC="$SCRIPT_DIR/../packaging/linux/49-tetherx.rules"
POLKIT_DST=/etc/polkit-1/rules.d/49-tetherx.rules
if [ -f "$POLKIT_SRC" ]; then
    if cmp -s "$POLKIT_SRC" "$POLKIT_DST" 2>/dev/null; then
        echo "PolicyKit rule already up to date ($POLKIT_DST)."
    else
        install -d -m 0755 /etc/polkit-1/rules.d
        install -o root -g root -m 0644 "$POLKIT_SRC" "$POLKIT_DST"
        echo "PolicyKit rule installed ($POLKIT_DST); polkitd picks it up without a restart."
    fi
else
    echo "warning: $POLKIT_SRC not found; install the rule with 'sudo tetherx setup-linux'." >&2
fi

# Optional: let the invoking user drive the system daemon from the CLI.
if [ "$ADD_GROUP" = 1 ]; then
    if id -nG "$OWNER" | tr ' ' '\n' | grep -qx tetherx; then
        echo "$OWNER is already in group tetherx."
    else
        usermod -aG tetherx "$OWNER"
        echo "Added $OWNER to group tetherx (log out and back in to use it)."
    fi
fi

# NetworkManager hotspots with autoconnect=no do not come back after suspend/resume.
if command -v nmcli >/dev/null 2>&1; then
    nmcli -g UUID,TYPE connection show 2>/dev/null | while IFS=: read -r uuid typ; do
        [ "$typ" = 802-11-wireless ] || continue
        mode=$(nmcli -g 802-11-wireless.mode connection show uuid "$uuid" 2>/dev/null || true)
        [ "$mode" = ap ] || continue
        auto=$(nmcli -g connection.autoconnect connection show uuid "$uuid" 2>/dev/null || true)
        name=$(nmcli -g connection.id connection show uuid "$uuid" 2>/dev/null || echo "$uuid")
        if [ "$auto" = yes ]; then
            echo "Hotspot '$name': autoconnect already on."
        elif [ "$FIX_HOTSPOT" = 1 ]; then
            nmcli connection modify uuid "$uuid" connection.autoconnect yes
            echo "Hotspot '$name': autoconnect turned on (returns after suspend)."
        else
            echo "Hotspot '$name' has autoconnect=$auto, so it won't come back after suspend. Fix:"
            echo "    nmcli connection modify '$name' connection.autoconnect yes"
            echo "  (or re-run this script with --hotspot-autoconnect)"
        fi
    done
fi

systemctl daemon-reload            # reloads unit files only; running services are untouched
systemctl enable tetherx.service   # start at boot; does not restart it now

# Per-user daemon: disable for the owner (best effort; needs their user manager).
if command -v runuser >/dev/null 2>&1; then
    OWNER_UID=$(id -u "$OWNER")
    runuser -u "$OWNER" -- env XDG_RUNTIME_DIR="/run/user/$OWNER_UID" \
        systemctl --user disable tetherx.service 2>/dev/null || true
fi

echo
echo "Done. TetherX will start at boot."
echo "  system service: $(systemctl is-enabled tetherx.service)"
echo "  running now:    $(systemctl is-active tetherx.service) (not restarted)"
