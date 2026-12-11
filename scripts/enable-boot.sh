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
set -eu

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
