# Galaxy S25 Ultra: one-time setup for app updates and laptop auto-join

Do these on the phone once. After that, updates are `scripts/phones/deploy-app.sh galaxy --apply`.

## 1. Join LaptopTV and turn on Wireless debugging (each update)
1. Wi-Fi: connect to **LaptopTV**. If it says "password invalid", add it by hand with
   security **WPA/WPA2-Personal**.
2. Settings > Developer options > **Wireless debugging** ON. (If it is greyed out, turn off
   Settings > Security > **Auto Blocker**.)
3. Laptop: `scripts/phones/deploy-app.sh galaxy` (dry run), then add `--apply`.
   The connect port changes every time Wireless debugging is toggled; the script finds it
   with `adb mdns services`. If it can't, read "IP address & Port" on the Wireless debugging
   screen and run `GALAXY_ADDR=<ip:port> scripts/phones/deploy-app.sh galaxy --apply`.
4. The script runs `adb disconnect` at the end (otherwise the TetherX daemon grabs the
   Galaxy as an "adb" phone). Turn Wireless debugging OFF afterwards.

Only if the laptop was never paired (or pairing was reset): Wireless debugging >
"Pair device with pairing code", then on the laptop `adb pair <ip:pairport>` and type the code.

## 2. Laptop hotspot auto-join (once, needs the new app with HotspotJoiner)
1. Turn **Location ON** (needed only during this step).
2. With adb connected (step 1), on the laptop:
   `adb -s <ip:port> shell am start -n dev.tetherx.app/.ui.MainActivity --es laptop_ssid LaptopTV --es laptop_psk '<hotspot password>'`
   (optional `--es laptop_bssid <aa:bb:..>`). Get the password with
   `nmcli -s -g 802-11-wireless-security.psk con show Hotspot` (do not paste it in chat or git).
3. A system dialog lists nearby Wi-Fi: tap **LaptopTV**, then Allow.
4. Location can go back off. In TetherX make sure **PC wireless bridge** is ON; it is
   remembered across reboots and app updates.

## 3. Laptop side note (dnsmasq "no internet for the Galaxy" rule)
`/etc/NetworkManager/dnsmasq-shared.d/tetherx-phones.conf` matches the Galaxy by MAC
`a6:8e:67:3c:f8:04` and DHCP name `Cheryl-s-S25-Ultra`. The app's auto-join uses
WifiNetworkSpecifier, which may connect with a different random MAC and may not send the
hostname (unverified). That is OK: a specifier network is app-only and never becomes the
phone's default network, so mom's apps keep using her mobile data even if the rule misses.
It only matters if she ALSO saves LaptopTV in Wi-Fi settings: then keep the saved network
on "Phone MAC" (Wi-Fi > LaptopTV > gear > MAC address type) so the MAC rule keeps matching.
To check after the first auto-join: `journalctl -u NetworkManager | grep -i dnsmasq-dhcp | tail`
and look for a new MAC/name on 10.42.0.x.
