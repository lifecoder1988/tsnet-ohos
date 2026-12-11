# tsnet-ohos

[![CI](https://github.com/lifecoder1988/tsnet-ohos/actions/workflows/ci.yml/badge.svg)](https://github.com/lifecoder1988/tsnet-ohos/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

[简体中文](README.zh-CN.md) | **English**

**Embedded userspace Tailscale (`tsnet`) for HarmonyOS NEXT (OpenHarmony) — zero system VPN privileges, zero Go compiler patches.**

`tsnet-ohos` lets any HarmonyOS NEXT Stage-model app join a [Tailscale](https://tailscale.com) or [Headscale](https://github.com/juanfont/headscale) tailnet directly inside the application process using WireGuard + gVisor netstack, exposing authenticated loopback **HTTP CONNECT** and **SOCKS5** proxies bound strictly to `127.0.0.1` with per-launch random credentials and realms.

---

## Why `tsnet-ohos`?

Running stock Go + `tailscale.com/tsnet` on HarmonyOS NEXT hits four subtle OS/sandbox walls. `tsnet-ohos` solves all four cleanly without modifying the Go toolchain:

| HarmonyOS NEXT Constraint | Root Cause | How `tsnet-ohos` Solves It |
| --- | --- | --- |
| `ld-musl` rejects Go `c-shared` `.so` | `GOOS=linux -buildmode=c-shared` emits initial-exec TLS (`R_AARCH64_TLS_TPREL64` / `R_X86_64_TPOFF64`) | Cross-compile with `GOOS=android -tags ohos,netgo,ts_omit_*`, linker version script (`tsnet_*` only), private HiLog bridge (`liblog.a`), and automated `llvm-readelf` ELF gates |
| TLS `x509: unknown authority` | HarmonyOS SELinux denies `opendir("/etc/ssl/certs")` to app UIDs | `ohoscompat.LoadSystemCerts` loads `/etc/ssl/certs/cacert.pem` directly via `x509.SetFallbackRoots` (idempotent `sync.Once`) |
| `netlinkrib: permission denied` | SELinux blocks `NETLINK_ROUTE` sockets; `GOOS=android` defaults `netmon` polling to 10m | `ohoscompat.RegisterNetmonFallback` discovers outbound IPs via zero-packet kernel UDP route probes, and `NotifyNetworkChange()` injects live `netmon.InjectEvent()` |
| `/data/local/tmp` & suspend socket reclaim | App sandboxes cannot write to `/data/local/tmp`, and suspended sockets can be reclaimed or squatted | `PrepareSandboxEnv` scopes temp/cache dirs inside validated `stateDir`; `Pause()` tears down loopback sockets; `Resume()` rebinds with freshly rotated 192-bit credentials & random HTTP realm |

---

## Architecture

```text
HarmonyOS NEXT App (ArkTS / Stage Model, API 12+)
 ├── @kit.NetworkKit (http.createHttp) / @kit.ArkWeb (Web)
 ├── @tsnet/ohos HAR
 │    ├── TsnetClient        (Serialized lifecycle, paused state, grace period, error codes)
 │    ├── HarmonyAppProxy    (setAppHttpProxy + safe ArkWeb auth + NetConnection observer)
 │    └── NativeTsnetBridge  (Typed wrapper over pure C11 N-API)
 └── libtsnet_ohos_napi.so   (Pure C11 N-API: detached bounded workers + TSFN, zero libc++_shared.so)
      └── libtsnet_ohos.so   (Go c-shared, ts_omit_* stripped, version-scripted tsnet_* ABI)
           ├── go/capi       (Generation-serialized dispatcher + panic recovery + HiLog redaction)
           ├── go/engine     (tsnet node, authenticated HTTP CONNECT & SOCKS5, anti-SSRF dialer)
           └── go/ohoscompat (Reusable HarmonyOS CA, netmon, DNS & sandbox compatibility layer)
```

### Key Features

- **Zero System VPN Permission**: Only requires `ohos.permission.INTERNET` and `ohos.permission.GET_NETWORK_INFO` (declared in `@tsnet/ohos` HAR). Coexists seamlessly with system VPNs.
- **Zero Cold-Start Overhead & Hardened Native Binaries**: Pure C11 N-API bridge (no `libc++_shared.so`, no leaked `_Unwind_*` or host `DT_RUNPATH`) lazily `dlopen()`s the 17 MB Go core on a background worker thread on first `start()`. Includes `ts_omit_logtail` + desktop/server stripping, Full RELRO/NX/stack-protector, and mobile `GOMEMLIMIT`/`GOGC` tuning.
- **Non-Invasive Data Plane + Real-Time Push Events**: Direct `tsnet.fetch()` (zero global proxy pollution / zero 407 boilerplate), `tsnet.openForward("host:port")` (local TCP mapping for `TCPSocket`, SSH, DBs, gRPC, and 3rd-party C++/Rust SDKs), and `tsnet.onEvent()` (real-time `WatchIPNBus` -> N-API TSFN push stream for `auth_url`, `peers_updated` Direct/DERP status, and `health_changed`).
- **Hardware-Backed HUKS Encryption & Defense-in-Depth**: `HarmonyHuksKeyStore.deriveStateKeyBase64()` pairs with Go's AES-256-GCM `EncryptedFileStore` so `tailscaled.state` is unreadable off-device; `proxyPassword` is stripped from public `TsnetStatus` broadcasts; per-launch 192-bit credentials & random HTTP `realm` rotate on resume; post-DNS loopback/SSRF blocking and auth-failure throttling protect the local proxy.
- **Deterministic Split Routing & Exit Nodes**: `tailnet_only` (`*.ts.net`, active MagicDNS suffix, `100.64.0.0/10`, `fd7a:115c:a1e0::/48`, `routeCidrs`, `routeSuffixes`, longest-suffix `routeOverrides`), `all_traffic`, and optional `exitNode` / `exitNodeAllowLanAccess`.
- **Headscale & Custom CA Ready**: `controlUrl` (HTTPS enforced by default) + `customRootCaPem` + `authUrl` surfacing for interactive login flows.

---

## Compatibility & Known Limitations

| Protocol / Capability | Status | Notes |
| --- | --- | --- |
| Direct `tsnet.fetch()` (HTTP/HTTPS/HTTP2) | Supported | Zero global proxy pollution, zero 407 auth boilerplate |
| `tsnet.openForward("host:port")` (TCP / SSH / DB / gRPC / Native SDK) | Supported | Dedicated `127.0.0.1:<port>` loopback forwarder; works with `TCPSocket` & any TCP client |
| `@kit.NetworkKit` (`http.createHttp`) | Supported | Pass `usingProxy: proxy.toHttpProxy() ?? true` |
| `@kit.ArkWeb` (`Web` HTTPS/H5) | Supported | Use `proxy.handleArkWebHttpAuth()` + `isBlockedLoopbackUrl()` |
| `wss://` WebSocket over CONNECT | Partial | Requires client proxy-auth support (or route via `openForward`) |
| `ws://` plain WebSocket / UDP / QUIC / HTTP3 | Unsupported | TCP only (no SOCKS5 UDP ASSOCIATE yet) |
| Subnet Router CIDRs & Exit Node | Supported | Configure `routeCidrs` and/or `exitNode` + `exitNodeAllowLanAccess` |
| Interactive OAuth / Peer Direct-vs-DERP Events | Supported | Subscribe via `tsnet.onEvent()` (`auth_url`, `peers_updated`, `health_changed`) |
| Hardware-Encrypted `tailscaled.state` | Supported | Pass `HarmonyHuksKeyStore.deriveStateKeyBase64()` into `stateEncryptionKeyBase64` |
| Hybrid Post-Quantum Security (HNDL Defense) | Partial | Data-plane WireGuard supports `X25519 + ML-KEM-768` (when peer `cap >= 152`) and Go TLS 1.3 prefers `X25519MLKEM768`; static node identity & `ts2021` control remain classical (see below) |
| `x86_64` OpenHarmony Emulator | Experimental | `GOOS=android` amd64 TLS slot assumptions differ from musl; verify on target emulator, `arm64-v8a` is primary |

---

## Repository Layout

```text
tsnet-ohos/
├── go/
│   ├── ohoscompat/     # Standalone HarmonyOS CA, netmon, DNS & sandbox compatibility package
│   ├── engine/         # Embedded tsnet engine, routing, HTTP CONNECT & SOCKS5 proxies
│   └── capi/           # Generation-serialized dispatcher, CGO ABI, HiLog bridge & export map
├── harmony/
│   ├── library/        # @tsnet/ohos HAR (ArkTS SDK + pure C11 N-API + Hypium unit tests)
│   └── entry/          # Minimal HarmonyOS NEXT Demo HAP
├── scripts/
│   ├── build-ohos.ps1  # Windows cross-compilation + ELF relocation/SONAME gate
│   ├── build-ohos.sh   # macOS/Linux cross-compilation + ELF gate
│   ├── verify.ps1      # Full Windows verification (Go + NDK + Hypium + Release HAR/ELF checks)
│   └── verify.sh       # Full macOS/Linux verification
├── SECURITY.md
└── THIRD_PARTY_LICENSES.md
```

---

## Quick Start

### Prerequisites

1. **Go 1.27+** (or Go 1.24+ with `GOTOOLCHAIN=auto`; `tailscale.com v1.106.4` requires Go `1.27.4`)
2. **DevEco Studio** or **HarmonyOS Command Line Tools** (OpenHarmony NDK + `ohpm` + `hvigorw`; HAR compatible with HarmonyOS `5.0.0(12)`+)

### 1. Build & Verify Everything

**Windows (PowerShell):**

```powershell
powershell -ExecutionPolicy Bypass -File scripts/verify.ps1
```

**macOS / Linux:**

```sh
./scripts/verify.sh
```

Outputs:
- `harmony/library/libs/{arm64-v8a,x86_64}/libtsnet_ohos.so`
- `harmony/library/build/default/outputs/default/library.har` (Release `@tsnet/ohos` HAR, verified unmangled `Index.d.ets`, pure C11 without `libc++_shared.so`, clean `arm64-v8a` packaging)
- `harmony/entry/build/default/outputs/default/entry-default-unsigned.hap`

### 2. Integrate `@tsnet/ohos` into Your HarmonyOS App

```ts
import { common } from '@kit.AbilityKit';
import { HarmonyAppProxy, NativeTsnetBridge, TsnetClient } from '@tsnet/ohos';

export async function startTailnet(context: common.UIAbilityContext): Promise<void> {
  const appCtx = context.getApplicationContext();
  const proxy = new HarmonyAppProxy();
  const tsnet = new TsnetClient(new NativeTsnetBridge(), proxy);

  // Recover tunnel immediately on Wi-Fi <-> 5G transitions via netmon.InjectEvent()
  proxy.startNetworkObserver(() => {
    tsnet.notifyNetworkChange().catch(() => {});
  });

  const status = await tsnet.start({
    stateDir: appCtx.filesDir + '/tsnet',
    hostname: 'my-harmony-app',
    authKey: 'tskey-auth-...',
    // controlUrl: 'https://headscale.example.com',
    // routeCidrs: ['10.20.0.0/16'],
    routeMode: 'tailnet_only',
  });

  console.info(`Connected: ${status.tailnetIp}, HTTP proxy: ${status.httpProxyAddr}`);
}
```

### 3. Direct Data Plane (`fetch` & `openForward`), HUKS Encryption & Push Events

```ts
import { HarmonyHuksKeyStore } from '@tsnet/ohos';

// 1. Hardware-backed AES-256-GCM encryption for tailscaled.state (TEE-bound)
const stateKey = await HarmonyHuksKeyStore.deriveStateKeyBase64();
await tsnet.start({
  stateDir: appCtx.filesDir + '/tsnet',
  hostname: 'my-harmony-app',
  stateEncryptionKeyBase64: stateKey,
});

// 2. Real-time push events (interactive OAuth URL, Direct vs DERP peer diagnostics)
tsnet.onEvent((ev) => {
  if (ev.type === 'auth_url') console.info('Open login URL:', ev.authUrl);
  if (ev.type === 'peers_updated') console.info('Online peers:', ev.peers.length);
});

// 3. Direct HTTP/HTTPS without touching global setAppHttpProxy
const res = await tsnet.fetch({ url: 'https://api.tailnet.ts.net/v1/health' });

// 4. Local TCP port forwarding for TCPSocket, SSH, PostgreSQL/Redis, gRPC, or C++ SDKs
const fwd = await tsnet.openForward('postgres.tailnet.ts.net:5432');
// Connect any TCP client to fwd.localHost : fwd.localPort
await fwd.close();
```

### 4. Using with `http.createHttp()` and `ArkWeb` (Secure Auth Pattern)

- **`@kit.NetworkKit` (`http.createHttp`)**: Pass `usingProxy: proxy.toHttpProxy() ?? true` so disconnected requests fall back to the OS proxy rather than disabling it.
- **`@kit.ArkWeb` (`Web`)**: Always use `proxy.handleArkWebHttpAuth(...)` (which enforces **both** `host` **and** the per-launch random `realm`) and block web content from loading loopback URLs via `onLoadIntercept`:

```ts
Web({ src: 'https://my-service.tailnet.ts.net/', controller: this.controller })
  .onLoadIntercept((event) => {
    const url = event?.data?.getRequestUrl() ?? '';
    return proxy.isBlockedLoopbackUrl(url);
  })
  .onHttpAuthRequest((event) => {
    if (!event) {
      return false;
    }
    return proxy.handleArkWebHttpAuth(
      event.host,
      event.realm,
      (u: string, p: string) => event.handler.confirm(u, p),
    );
  })
```

### 4. Lifecycle Integration (`UIAbility`)

Use a background grace period (`schedulePause(20000)`) so short app switches (e.g. copying an auth key or browser OAuth) do not tear down live WireGuard tunnels, and always clean up the network observer in `async onDestroy()`:

```ts
onForeground(): void {
  tsnet.cancelScheduledPause();
  tsnet.resume().catch(() => {});
}
onBackground(): void {
  tsnet.schedulePause(20000);
}
async onDestroy(): Promise<void> {
  proxy.stopNetworkObserver();
  await tsnet.stop().catch(() => {});
}
```

---

## Using `go/ohoscompat` Standalone

If you are building your own Go `c-shared` library for HarmonyOS NEXT (even without `@tsnet/ohos`), import `ohoscompat` directly (release tags follow Go nested module convention `go/vX.Y.Z`):

```go
import "github.com/lifecoder1988/tsnet-ohos/go/ohoscompat"

func init() {
    ohoscompat.Init() // Safe to call multiple times: loads cacert.pem & registers netmon fallback
}
```

---

## Post-Quantum Security

`tsnet-ohos` provides **hybrid post-quantum forward secrecy (defense against Harvest Now, Decrypt Later)** rather than full end-to-end post-quantum authentication across every control plane layer. Based on the pinned Go `1.27.4` + `tailscale.com v1.106.4` stack:

- **Data Plane (WireGuard Tunnel) — Conditional Hybrid PQ Forward Secrecy**: Bundles `tailscale.com v1.106.4` (`CurrentCapabilityVersion = 152`) and `wireguard-go` hybrid handshakes (`Noise_IKhfs+psk2_25519+MLKEM768_ChaChaPoly_BLAKE2s`, combining `X25519 + ML-KEM-768` with 256-bit `ChaCha20-Poly1305` + `BLAKE2s`). Automatically negotiated whenever the peer also supports `cap >= 152` and `DisableHybridHandshakes` is not set; transparently falls back to classical `X25519` for older peers. Long-term static node identity keys remain classical Curve25519 (no PQ signature authentication yet).
- **Control Plane & Relays (Control / DERP) — Transport-Dependent**: Go `1.27.4` `crypto/tls` defaults to preferring `X25519MLKEM768` for HTTPS / TLS 1.3 connections (when supported by the server), while Tailscale's `ts2021` Noise control transport itself still uses classical `Noise_IK_25519`. For self-hosted Headscale deployments, terminate TLS 1.3 with `X25519MLKEM768` enabled on the reverse proxy.
- **Local Loopback Proxy (`127.0.0.1`)**: Localhost-only (never traverses external networks) and authenticated with per-launch/per-resume rotated **192-bit** high-entropy symmetric credentials.

---

## Security & License

- See [SECURITY.md](SECURITY.md) for threat model details and private vulnerability reporting.
- `tsnet-ohos` is licensed under the [MIT License](LICENSE).
- Binary redistributions include upstream Tailscale (BSD-3-Clause), gVisor (Apache-2.0), WireGuard-Go (MIT), and Go stdlib notices — see [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md).
