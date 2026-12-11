# tsnet-ohos

**Embed official Tailscale (`tsnet`) directly inside HarmonyOS NEXT (OpenHarmony) applications — zero system VPN privileges, zero Go compiler forks, direct WireGuard P2P over Wi-Fi & 5G.**

[简体中文](./README.zh-CN.md)

---

## Why tsnet-ohos?

Running upstream Go `tailscale.com/tsnet` inside a real HarmonyOS NEXT application hits four distinct platform roadblocks. **tsnet-ohos** solves all four cleanly using upstream Go and the official OpenHarmony NDK:

| # | HarmonyOS NEXT Failure | Root Cause | How `tsnet-ohos` Solves It |
|---|---|---|---|
| 1 | `Error relocating libtsnet_ohos.so: initial-exec TLS resolves to dynamic definition` | Go's `GOOS=linux -buildmode=c-shared` emits `R_AARCH64_TLS_TPREL64` / `R_X86_64_TPOFF64`, which HarmonyOS `ld-musl` rejects on `dlopen`. | Compiles with `GOOS=android -tags ohos,netgo` + a tiny `liblog.a` bridge forwarding Go panic logs to HarmonyOS `OH_LOG_Print` (`libhilog_ndk.z.so`), plus `-Wl,-soname,libtsnet_ohos.so`. Automated `llvm-readelf` gate verifies **zero** `TLS_TPREL`/`TPOFF` relocations. |
| 2 | `x509: certificate signed by unknown authority` | HarmonyOS SELinux denies `opendir("/etc/ssl/certs")` (`EACCES`), while shipping its 125-root bundle at `/etc/ssl/certs/cacert.pem` (not in Go's `root_linux.go` list). | `ohoscompat.LoadSystemCerts()` reads `/etc/ssl/certs/cacert.pem` directly, sets `SSL_CERT_FILE`, and registers `x509.SetFallbackRoots(pool)`. |
| 3 | `tsnet.Up: route ip+net: netlinkrib: permission denied` | HarmonyOS SELinux denies `NETLINK_ROUTE` (`RTM_GETLINK`) to app UIDs, breaking `net.Interfaces()` and `netmon.New()`. | `ohoscompat.RegisterNetmonFallback()` registers an official `tailscale.com/net/netmon.RegisterInterfaceGetter` that discovers outbound IPv4/IPv6 source addresses via the kernel UDP routing table (zero packets sent). |
| 4 | App sandbox write failures & background socket reclaim | `GOOS=android` defaults `os.TempDir()` to `/data/local/tmp` (inaccessible in HarmonyOS sandboxes), and mobile OSes can reclaim loopback listeners while suspended. | `ohoscompat.PrepareSandboxEnv()` points `TMPDIR`/`HOME`/`XDG_*` into `context.filesDir`, and `engine.Engine` automatically rebinds dead loopback listeners on `Resume()` / `NotifyNetworkChange()`. |

---

## Architecture

```
HarmonyOS NEXT App Process (No VpnExtensionAbility / No System VPN Conflict)
├── ArkUI / ArkTS (@tsnet/ohos HAR)
│   ├── TsnetClient          (Async lifecycle & state subscription)
│   └── HarmonyAppProxy      (connection.setAppHttpProxy + NetConnection observer)
├── C++ N-API Worker Bridge  (libtsnet_ohos_napi.so, napi_create_async_work)
└── Go Native Core           (libtsnet_ohos.so, arm64-v8a & x86_64)
    ├── ohoscompat           (CA roots, netmon UDP fallback, sandbox env)
    ├── engine               (Authenticated loopback HTTP CONNECT + SOCKS5 proxies)
    └── tailscale.com/tsnet  (Userspace WireGuard + gVisor + MagicDNS + DERP/P2P)
```

### Key Features

- **Zero System VPN Conflict**: Runs entirely in userspace inside your app process and routes app traffic through an authenticated `127.0.0.1:<ephemeral-port>` HTTP CONNECT proxy (via `connection.setAppHttpProxy`) and/or SOCKS5 proxy (RFC 1928 + RFC 1929).
- **Per-Launch Random Credentials**: Loopback HTTP & SOCKS5 proxies enforce constant-time Basic/RFC 1929 authentication with a 192-bit random password generated on each launch.
- **Tailscale Cloud & Headscale Ready**: Supports `controlUrl`, reusable/ephemeral auth keys, `tailnet_only` split-tunneling (`*.ts.net`, `100.64.0.0/10`, `fd7a:115c:a1e0::/48`, plus custom `routeSuffixes` / `routeOverrides`), or `all_traffic` routing.
- **Non-Blocking ArkTS API**: Every Go call executes on a C++ N-API async worker thread so the ArkUI main thread never blocks.
- **Real Hardware Verified**: Tested on physical HarmonyOS NEXT (`arm64-v8a`) over both Wi-Fi and 5G cellular with direct WireGuard P2P connectivity.

---

## Repository Layout

```
tsnet-ohos/
├── go/
│   ├── ohoscompat/          # Reusable HarmonyOS Go runtime compatibility package
│   ├── engine/              # Embedded tsnet engine + HTTP CONNECT + SOCKS5 proxies
│   └── capi/                # C-shared ABI (libtsnet_ohos.so)
├── scripts/
│   ├── build-ohos.ps1       # Windows cross-build (arm64-v8a + x86_64) + ELF checks
│   ├── build-ohos.sh        # macOS / Linux cross-build + ELF checks
│   ├── verify.ps1           # Full Go + Native + Hypium + HAR/HAP verification
│   └── verify.sh            # macOS / Linux equivalent
└── harmony/
    ├── library/             # @tsnet/ohos HAR (ArkTS + C++ N-API + Go .so)
    └── entry/               # Minimal runnable HarmonyOS Demo App
```

---

## Quick Start

### Prerequisites

- **Go** 1.24+ (tested with Go 1.27)
- **DevEco Studio** (or HarmonyOS Command Line Tools) with OpenHarmony native NDK (`clang`, `llvm-ar`, `llvm-readelf`, `ohpm`, `hvigorw`)

### 1. Build Native Libraries & Verify Everything

On **Windows (PowerShell)**:
```powershell
powershell -ExecutionPolicy Bypass -File scripts/verify.ps1
```

On **macOS / Linux**:
```sh
export DEVECO_SDK_HOME="/Applications/DevEco-Studio.app/Contents/sdk"
./scripts/verify.sh
```

This builds `harmony/library/libs/{arm64-v8a,x86_64}/libtsnet_ohos.so`, verifies zero `initial-exec TLS` relocations, runs all Go & Hypium unit tests, builds the release `@tsnet/ohos` HAR, and builds the Demo HAP.

### 2. Use `@tsnet/ohos` in Your HarmonyOS App

Add `@tsnet/ohos` to your `oh-package.json5` and request `ohos.permission.INTERNET` + `ohos.permission.GET_NETWORK_INFO` in `module.json5`:

```ts
import { common } from '@kit.AbilityKit';
import { HarmonyAppProxy, NativeTsnetBridge, TsnetClient } from '@tsnet/ohos';

const proxy = new HarmonyAppProxy();
const tsnet = new TsnetClient(new NativeTsnetBridge(), proxy);

// Automatically recover listeners & refresh route on Wi-Fi <-> 5G changes
proxy.startNetworkObserver(() => {
  tsnet.notifyNetworkChange().catch(() => {});
});

const status = await tsnet.start({
  stateDir: context.filesDir + '/tsnet',
  hostname: 'my-harmony-app',
  authKey: 'tskey-auth-...', // Tailscale or Headscale auth key
  // controlUrl: 'https://headscale.example.com', // optional for Headscale
  routeMode: 'tailnet_only',
  routeSuffixes: ['.internal.example.com'],
});

console.info('Connected! Tailnet IP:', status.tailnetIp);
console.info('HTTP proxy:', status.httpProxyAddr, 'SOCKS5 proxy:', status.socks5ProxyAddr);
```

### 3. Using with `http.createHttp()` and `ArkWeb`

- **`@kit.NetworkKit` (`http.createHttp`)**: Pass `usingProxy: proxy.toHttpProxy() ?? false` in `HttpRequestOptions`.
- **`@kit.ArkWeb` (`Web`)**: `HarmonyAppProxy` calls `connection.setAppHttpProxy(...)` automatically. Add `.onHttpAuthRequest(...)` to answer `407 Proxy Authentication Required` cleanly:

```ts
Web({ src: 'https://my-service.tailnet.ts.net/', controller: this.controller })
  .onHttpAuthRequest((event) => {
    const ep = proxy.currentEndpoint();
    if (event && ep && (event.host === '127.0.0.1' || event.realm === 'tsnet-ohos')) {
      return event.handler.confirm(ep.username, ep.password);
    }
    return false;
  })
```

### 4. Lifecycle Integration (`UIAbility`)

Hook `EntryAbility.onForeground()` / `onBackground()` / `onDestroy()` to pause `tsnet` when backgrounded and automatically rebind any reclaimed loopback sockets on resume:

```ts
onForeground(): void { tsnet.resume().catch(() => {}); }
onBackground(): void { tsnet.pause().catch(() => {}); }
onDestroy(): void { tsnet.stop().catch(() => {}); }
```

---

## Using `go/ohoscompat` Standalone

If you are building your own Go c-shared library for HarmonyOS NEXT (even without `@tsnet/ohos`), you can import `ohoscompat` directly:

```go
import "github.com/lifecoder1988/tsnet-ohos/go/ohoscompat"

func init() {
    ohoscompat.Init()
}
```

---

## Security Notes

- Never hardcode long-lived or reusable Tailscale Auth Keys into a shipped client binary. For multi-user apps, mint **single-use, short-lived, tagged** (`tag:...`) auth keys on your backend after authenticating the user.
- Loopback proxies bind strictly to `127.0.0.1` and require per-launch random credentials.

## License

MIT License — see [LICENSE](./LICENSE). Tailscale `tsnet` is licensed under BSD-3-Clause by Tailscale Inc.
