# Security Policy

## Supported Versions

| Version | Supported |
| --- | --- |
| 0.2.x | Yes |
| < 0.2 | No (upgrade to 0.2.x) |

## Security Architecture Notes

- Local HTTP CONNECT and SOCKS5 proxies bind strictly to `127.0.0.1:0` and require per-launch 192-bit random credentials verified with constant-time comparison.
- Credentials and HTTP Basic `realm` rotate automatically whenever loopback listeners are recreated across background suspension (`Pause`/`Resume`).
- Direct dials block loopback (`127.0.0.0/8`, `::1`), unspecified (`0.0.0.0`, `::`), link-local, multicast, and self-proxy ports post-DNS resolution to defend against SSRF, DNS rebinding, and recursive proxy loops.
- When embedding `ArkWeb`, always use `HarmonyAppProxy.handleArkWebHttpAuth()` and `HarmonyAppProxy.isBlockedLoopbackUrl()` instead of matching `host` or `realm` with `||`.
- `tailscaled.state` contains the node's WireGuard identity key. Store it in the application's private encrypted EL2 sandbox (`filesDir`) and exclude it from cloud backup / device cloning.

## Reporting a Vulnerability

Please do not open a public GitHub issue for security vulnerabilities. Instead, report privately via GitHub Security Advisories for this repository and include reproduction steps, affected versions, and impact.
