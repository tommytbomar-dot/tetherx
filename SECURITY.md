# Security Policy

## Supported Versions

| Version | Supported |
| :--- | :--- |
| `1.5.x` | Yes |
| `< 1.5.0` | No (please upgrade to the latest release) |

## Reporting a Vulnerability

Please **do not** open a public GitHub issue for security vulnerabilities.

Instead, report vulnerabilities privately using **GitHub Security Advisories**:
1. Open the repository on GitHub and go to **Security** -> **Advisories** -> **Report a vulnerability**.
2. Include:
   - Affected version and platform (Linux / macOS / Windows / Android / iOS)
   - Steps to reproduce or proof of concept
   - Impact assessment and any suggested mitigation

## Verifying Downloads

Every official release published at [github.com/tommytbomar-dot/tetherx/releases](https://github.com/tommytbomar-dot/tetherx/releases/latest) includes `SHA256SUMS.txt` and `latest.json`. Always verify checksums before installing:

```sh
# Linux / macOS
sha256sum -c SHA256SUMS.txt --ignore-missing
```

```powershell
# Windows (PowerShell)
Get-FileHash .\TetherX-Setup-1.5.0-x64.exe -Algorithm SHA256
```

The 1-line Linux/macOS installer (`https://tommytbomar-dot.github.io/tetherx/install.sh`) verifies `SHA256SUMS.txt` automatically and aborts on any mismatch.

## Security Design Notes

- **Local-only control plane:** the Web UI/API binds to `127.0.0.1:17420`, and the Linux Unix control socket is owned by `tetherx:tetherx` (`0660`).
- **Least-privilege Linux rules:** PolicyKit grants are scoped strictly to `subject.user === "tetherx"` with an explicit action allowlist (no blanket `plugdev` grant).
- **Offline Ed25519 licensing & updates:** TetherX Pro license keys (`TXPRO-1.*`) and update manifests are verified locally with Ed25519; no license server is contacted.
- **Zero telemetry:** TetherX sends no analytics, ads, crash reports, or tracking data to any server.
