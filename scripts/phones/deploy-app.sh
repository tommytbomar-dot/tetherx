#!/usr/bin/env bash
# deploy-app.sh <pixel|galaxy> [--apply] [--debug]
# Build + install the TetherX phone app (dev.tetherx.app) over the existing install, keeping its
# signature, grants and pairing. DRY-RUN by default: read-only checks run, changes are printed.
#
# Signing: both build variants are signed with ~/.android/debug.keystore, which is byte-identical
# to ~/TetherX-keys/tetherx-app-signing.keystore (cert SHA-256 be91bff5...6118fe). The installed
# apps are release (non-debuggable) builds with that cert, so we build assembleRelease.
# The script refuses to install if the built APK's cert differs from the installed app's.
set -euo pipefail

PKG=dev.tetherx.app
PIXEL_SERIAL=57190DLCQ0065M
EXPECT_CERT=be91bff58927d0b0b54d3f3384ded0fa69ffd61b2512337a4c015d55211618fe
REPO=$(cd "$(dirname "$0")/../.." && pwd)
ANDROID_DIR=$REPO/android
BT=${ANDROID_BUILD_TOOLS:-$HOME/Android/Sdk/build-tools/35.0.0}
APKSIGNER=$BT/apksigner
export JAVA_HOME=${JAVA_HOME_17:-/usr/lib/jvm/java-17-openjdk-amd64}
export ANDROID_HOME=${ANDROID_HOME:-$HOME/Android/Sdk}   # workspace copies lack local.properties

target=${1:-}; shift || true
APPLY=0; VARIANT=release
for a in "$@"; do
  case $a in --apply) APPLY=1 ;; --debug) VARIANT=debug ;; *) echo "unknown arg $a" >&2; exit 2 ;; esac
done
case $target in pixel|galaxy) ;; *) echo "usage: $0 <pixel|galaxy> [--apply] [--debug]" >&2; exit 2 ;; esac

say()  { printf '\n== %s\n' "$*"; }
# run: changes something -> only printed unless --apply
run()  { if ((APPLY)); then echo "+ $*"; "$@"; else echo "[dry-run] $*"; fi; }
# ro: read-only, always runs
ro()   { "$@"; }
die()  { echo "ERROR: $*" >&2; exit 1; }
WORK=$(mktemp -d "${TMPDIR:-/tmp}/tx-deploy.XXXXXX"); trap 'rm -rf "$WORK"' EXIT

# ---------- 1. find the phone ----------
SERIAL=""; CONNECTED_BY_US=""
if [[ $target == pixel ]]; then
  SERIAL=$PIXEL_SERIAL
  ro adb devices | grep -q "^$SERIAL[[:space:]]*device" || die "Pixel $SERIAL not in 'adb devices' (USB plugged in, debugging on?)"
else
  say "Galaxy: wireless debugging discovery (adb mdns services)"
  ro adb mdns services || true
  # _adb-tls-connect = already-paired phone advertising its (changing) connect port.
  ep=$(adb mdns services 2>/dev/null | awk '/_adb-tls-connect/ {print $NF}' | head -1 || true)
  if [[ -n ${GALAXY_ADDR:-} ]]; then ep=$GALAXY_ADDR; fi
  if [[ -z $ep ]]; then
    ep="<galaxy-ip:port>"
    echo "No _adb-tls-connect service seen. On the Galaxy: Settings > Developer options > Wireless debugging ON"
    echo "(must be on LaptopTV). Or pass GALAXY_ADDR=ip:port from that screen. Not paired? see GALAXY-SETUP.md."
    ((APPLY)) && die "Galaxy not discoverable"
  fi
  run adb connect "$ep"
  CONNECTED_BY_US=$ep; SERIAL=$ep
  # Daemon grabs an adb-connected phone as an "adb" transport: always disconnect at the end.
  trap 'rm -rf "$WORK"; if [[ -n $CONNECTED_BY_US ]]; then run adb disconnect "$CONNECTED_BY_US"; fi' EXIT
fi
A=(adb -s "$SERIAL")

# ---------- 2. what is installed now ----------
say "Installed app on $target ($SERIAL)"
INST_CERT=""
if ((APPLY)) || [[ $target == pixel ]]; then
  ro "${A[@]}" shell dumpsys package $PKG | grep -E 'versionCode|versionName|signatures|^ *flags=' | sed 's/^ */  /' | head -6 || true
  path=$("${A[@]}" shell pm path $PKG 2>/dev/null | sed -n 's/^package://p' | tr -d '\r' | head -1)
  if [[ -n $path ]]; then
    "${A[@]}" pull "$path" "$WORK/installed.apk" >/dev/null
    INST_CERT=$("$APKSIGNER" verify --print-certs "$WORK/installed.apk" | awk -F': ' '/Signer #1 certificate SHA-256/ {print $2}')
    echo "  installed cert SHA-256: $INST_CERT"
    [[ $INST_CERT == "$EXPECT_CERT" ]] || die "installed app is NOT signed with the TetherX key; install -r would fail (INSTALL_FAILED_UPDATE_INCOMPATIBLE). Do not uninstall (loses grants/pairing) - find the matching key."
  else
    echo "  $PKG not installed (fresh install)"
  fi
else
  echo "[dry-run] (phone not connected) would check dumpsys + pull base.apk and compare cert to $EXPECT_CERT"
fi

# ---------- 3. build ----------
say "Build ($VARIANT) offline with Java 17"
cmp -s "$HOME/.android/debug.keystore" "$HOME/TetherX-keys/tetherx-app-signing.keystore" \
  || die "~/.android/debug.keystore differs from ~/TetherX-keys/tetherx-app-signing.keystore (restore it per keys README)"
TASK=assemble${VARIANT^}
APK=$ANDROID_DIR/app/build/outputs/apk/$VARIANT/app-$VARIANT.apk
run bash -c "cd '$ANDROID_DIR' && ./gradlew --offline -q $TASK"
if [[ -f $APK ]]; then
  NEW_CERT=$("$APKSIGNER" verify --print-certs "$APK" | awk -F': ' '/Signer #1 certificate SHA-256/ {print $2}')
  echo "  $APK  ($(stat -c '%y' "$APK" | cut -d. -f1))"
  echo "  built cert SHA-256: $NEW_CERT"
  [[ $NEW_CERT == "$EXPECT_CERT" ]] || die "built APK cert mismatch"
  ver=$("$BT/aapt2" dump badging "$APK" 2>/dev/null | sed -n "s/^package: .*versionCode='\([0-9]*\)' versionName='\([^']*\)'.*/versionCode=\1 versionName=\2/p")
  echo "  built: $ver"
else
  echo "  (no APK yet at $APK; --apply builds it)"
fi

# ---------- 4. install ----------
say "Install (phone's TetherX link drops a few seconds; daemon holds routes 90 s)"
run "${A[@]}" install -r "$APK"

# ---------- 5. re-apply grants (idempotent; same set used 2026-12-11 on the Galaxy) ----------
say "Grants"
for p in android.permission.POST_NOTIFICATIONS android.permission.NEARBY_WIFI_DEVICES android.permission.ACCESS_LOCAL_NETWORK; do
  run "${A[@]}" shell pm grant $PKG $p || true
done
run "${A[@]}" shell cmd deviceidle whitelist +$PKG
run "${A[@]}" shell cmd appops set $PKG RUN_IN_BACKGROUND allow
run "${A[@]}" shell cmd appops set $PKG RUN_ANY_IN_BACKGROUND allow
run "${A[@]}" shell cmd appops set $PKG ACTIVATE_VPN allow
run "${A[@]}" shell cmd appops set $PKG AUTO_REVOKE_PERMISSIONS_IF_UNUSED ignore
run "${A[@]}" shell cmd appops set $PKG SYSTEM_EXEMPT_FROM_POWER_RESTRICTIONS allow || true
run "${A[@]}" shell am set-standby-bucket $PKG exempt || run "${A[@]}" shell am set-standby-bucket $PKG active

# ---------- 6. bridge back ----------
# MY_PACKAGE_REPLACED -> BootReceiver restores a remembered bridge by itself. If the service is
# not up after 8 s, an explicit auto_start launch starts it (restores remembered features).
say "Bridge restart"
if ((APPLY)); then
  sleep 8
  if "${A[@]}" shell dumpsys activity services $PKG | grep -q TetherXService; then
    echo "  TetherXService running (restored by MY_PACKAGE_REPLACED)"
  else
    run "${A[@]}" shell am start -n $PKG/.ui.MainActivity --ez auto_start true
  fi
  "${A[@]}" shell dumpsys package $PKG | grep -E 'versionCode|versionName' | head -2
  curl -s --max-time 3 http://127.0.0.1:17420/api/devices | head -c 600; echo
else
  echo "[dry-run] wait 8 s; if TetherXService not in 'dumpsys activity services' ->"
  echo "[dry-run] ${A[*]} shell am start -n $PKG/.ui.MainActivity --ez auto_start true"
  echo "[dry-run] curl http://127.0.0.1:17420/api/devices  (expect $target connected)"
fi
((APPLY)) || echo -e "\nDRY-RUN only. Re-run with --apply to do it."
