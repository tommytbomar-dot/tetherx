# Prebuilt libraries

Files here are added with `implementation(files(...))` in `app/build.gradle.kts`. The build runs
offline, so nothing here comes from Maven.

## hev-socks5-tunnel.aar

- What: the prebuilt Android AAR of [hev-socks5-tunnel](https://github.com/heiher/hev-socks5-tunnel)
  release **2.21.0** (tun2socks written in C; arm64-v8a, armeabi-v7a, x86, x86_64).
- URL: https://github.com/heiher/hev-socks5-tunnel/releases/download/2.21.0/hev-socks5-tunnel.aar
- SHA-256: `1bbdf035cf1185bcff63a3c8396b4949cff8cf385023d3f4d16dff786902ad34` (625,470 bytes)
- License: MIT (Copyright (c) 2022 hev). The native library also contains lwIP (BSD-3-Clause,
  Swedish Institute of Computer Science), whose notice must ship with the binary. Both texts are in
  `src/main/assets/licenses/hev-socks5-tunnel.txt`, which is packaged into the APK.
- Used by: Client mode only (`dev.tetherx.app.client.ClientVpnService`, process `:client`).
- Contents: `classes.jar` (one class, `hev.htproxy.TProxyService`), `proguard.txt`
  (`-keep class hev.htproxy.** { *; }`) and `jni/<abi>/libhev-socks5-tunnel.so`.
  The JNI natives are bound by that exact class name, so it must not be renamed or obfuscated.
- API (all static): `TProxyStartService(String configPath, int tunFd): boolean` starts its own
  pthread and returns at once; `TProxyStopService(): boolean` blocks until that thread exits;
  `TProxyIsRunning(): boolean`; `TProxyGetStats(): long[]` = {txPackets, txBytes, rxPackets,
  rxBytes}. hev never closes the TUN fd: the caller closes it after `TProxyStopService()`.
- Min SDK: the AAR manifest says 29 and the `.so` files use native ELF TLS, which Android only
  supports from API 29. The app's minSdk stays lower, so `AndroidManifest.xml` has
  `tools:overrideLibrary="hev.socks5.tunnel"` and client mode is gated at runtime on
  `Build.VERSION.SDK_INT >= 29`. Never load the library below API 29.

To update: download the new release asset, compare its SHA-256 with the digest on the release page,
update the hash here and in `app/build.gradle.kts`, re-check the class and method names
(`unzip classes.jar` and `javap -p`), and re-check the YAML keys used in `client/HevConfig.kt`.
