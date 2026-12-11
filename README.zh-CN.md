# tsnet-ohos

**将 Tailscale 官方 `tsnet`（纯用户态 WireGuard）直接内嵌到 HarmonyOS NEXT（鸿蒙原生）应用中——无需系统 VPN 权限、无需魔改 Go 编译器、Wi-Fi 与 5G 下直连 Tailnet。**

[English](./README.md)

---

## 为什么要做 tsnet-ohos？

在真实的 HarmonyOS NEXT 设备上直接编译运行标准 Go / `tailscale.com/tsnet`，会连踩 4 个底层平台大坑。**tsnet-ohos** 使用上游标准 Go 与官方 OpenHarmony NDK 干净地解决了全部 4 个问题：

| # | 鸿蒙真机报错 | 底层根因 | `tsnet-ohos` 的解法 |
|---|---|---|---|
| 1 | `Error relocating libtsnet_ohos.so: initial-exec TLS resolves to dynamic definition` | Go 的 `GOOS=linux -buildmode=c-shared` 会生成 `R_AARCH64_TLS_TPREL64` / `R_X86_64_TPOFF64`，鸿蒙 `ld-musl` 的 `dlopen` 会直接拒载。 | 使用 `GOOS=android -tags ohos,netgo` + 轻量 `liblog.a` 桥接（将 Go 运行时日志直接转发至鸿蒙 `OH_LOG_Print` / `libhilog_ndk.z.so`）+ `-Wl,-soname,libtsnet_ohos.so`；构建脚本自动用 `llvm-readelf` 校验 **0 条** `TLS_TPREL`/`TPOFF` 重定位。 |
| 2 | `x509: certificate signed by unknown authority` | 鸿蒙 SELinux 禁止应用 `opendir("/etc/ssl/certs")`（`Permission denied`），但把 125 个系统根证书放在可直接 `open` 的 `/etc/ssl/certs/cacert.pem`（不在 Go `root_linux.go` 默认列表中）。 | `ohoscompat.LoadSystemCerts()` 直接读取 `/etc/ssl/certs/cacert.pem`，同时设置 `SSL_CERT_FILE` 并注册 `x509.SetFallbackRoots(pool)`。 |
| 3 | `tsnet.Up: route ip+net: netlinkrib: permission denied` | 鸿蒙 SELinux 禁止应用 UID 调用 `NETLINK_ROUTE` 枚举网卡，导致 `net.Interfaces()` 与 `netmon.New()` 启动失败。 | `ohoscompat.RegisterNetmonFallback()` 注册 Tailscale 官方 `netmon.RegisterInterfaceGetter`，回落到内核 UDP 路由表探测出口 IPv4/IPv6 地址（不发送任何网络包）。 |
| 4 | 沙箱写临时目录失败 & 后台挂起回环端口被回收 | `GOOS=android` 默认把 `os.TempDir()` 指向 `/data/local/tmp`（鸿蒙沙箱不可写）；移动端进后台挂起时系统可能回收监听 socket。 | `ohoscompat.PrepareSandboxEnv()` 将 `TMPDIR`/`HOME`/`XDG_*` 指向应用 `filesDir`；`engine.Engine` 在 `Resume()` / `NotifyNetworkChange()` 时自动检测并重建失效的回环监听器。 |

---

## 整体架构

```
HarmonyOS NEXT 应用进程（无需 VpnExtensionAbility / 零系统 VPN 冲突）
├── ArkUI / ArkTS（@tsnet/ohos HAR 库）
│   ├── TsnetClient          （异步生命周期管理与状态订阅）
│   └── HarmonyAppProxy      （connection.setAppHttpProxy + NetConnection 网络监听）
├── C++ N-API 异步桥接层      （libtsnet_ohos_napi.so，napi_create_async_work 线程池）
└── Go 原生核心库             （libtsnet_ohos.so，支持 arm64-v8a & x86_64）
    ├── ohoscompat           （系统 CA 证书、netmon UDP 探测回落、沙箱目录环境）
    ├── engine               （带随机凭据鉴权的回环 HTTP CONNECT + SOCKS5 代理）
    └── tailscale.com/tsnet  （用户态 WireGuard + gVisor + MagicDNS + DERP/P2P）
```

### 核心特性

- **零系统 VPN 冲突**：完全运行在应用进程用户态，通过带每次启动随机密码鉴权的 `127.0.0.1:<随机端口>` HTTP CONNECT 代理（配合 `connection.setAppHttpProxy`）及 SOCKS5 代理（RFC 1928 + RFC 1929）接管应用内流量，不影响手机上其他 App 或系统 VPN。
- **支持 Tailscale 官方与自建 Headscale**：支持自定义 `controlUrl`、一次性/临时节点 `authKey`、`tailnet_only` 智能分流（`*.ts.net`、`100.64.0.0/10`、`fd7a:115c:a1e0::/48` 及自定义 `routeSuffixes` / `routeOverrides`）或 `all_traffic` 全流量代理。
- **不阻塞主线程**：所有 Go 调用均通过 C++ N-API `napi_create_async_work` 在工作线程执行。
- **真机实测验证**：已在鸿蒙真机（`arm64-v8a`）完成 Wi-Fi 与 5G 蜂窝网络下 WireGuard P2P 直连验证。

---

## 快速开始

### 环境准备

- **Go** 1.24+（已验证 Go 1.27）
- **DevEco Studio** 或 **HarmonyOS Command Line Tools**（含 OpenHarmony NDK、`ohpm`、`hvigorw`）

### 1. 一键编译与全量验证

**Windows（PowerShell）**：
```powershell
powershell -ExecutionPolicy Bypass -File scripts/verify.ps1
```

**macOS / Linux**：
```sh
export DEVECO_SDK_HOME="/Applications/DevEco-Studio.app/Contents/sdk"
./scripts/verify.sh
```

脚本会自动完成：Go `vet` & 单测 → 交叉编译 `arm64-v8a` / `x86_64` 双架构 `libtsnet_ohos.so` → ELF `SONAME` / `DT_NEEDED` / 0 TLS 重定位校验 → `@tsnet/ohos` Hypium 单测 → Release HAR 与 Demo HAP 构建。

### 2. 在自己的鸿蒙应用中接入 `@tsnet/ohos`

在 `module.json5` 声明 `ohos.permission.INTERNET` 和 `ohos.permission.GET_NETWORK_INFO`，然后调用：

```ts
import { HarmonyAppProxy, NativeTsnetBridge, TsnetClient } from '@tsnet/ohos';

const proxy = new HarmonyAppProxy();
const tsnet = new TsnetClient(new NativeTsnetBridge(), proxy);

// 监听 Wi-Fi / 5G 切换自动恢复隧道与回环代理
proxy.startNetworkObserver(() => {
  tsnet.notifyNetworkChange().catch(() => {});
});

const status = await tsnet.start({
  stateDir: context.filesDir + '/tsnet',
  hostname: 'my-harmony-app',
  authKey: 'tskey-auth-...', // Tailscale 或 Headscale 预授权密钥
  // controlUrl: 'https://headscale.example.com', // 自建 Headscale 时填写
  routeMode: 'tailnet_only',
  routeSuffixes: ['.internal.example.com'],
});

console.info('已连接 Tailnet IP:', status.tailnetIp);
```

### 3. 搭配 `http.createHttp()` 与 `ArkWeb` 使用

- **`@kit.NetworkKit` (`http.createHttp`)**：在 `HttpRequestOptions` 中传入 `usingProxy: proxy.toHttpProxy() ?? false`。
- **`@kit.ArkWeb` (`Web`)**：`HarmonyAppProxy` 会自动调用 `connection.setAppHttpProxy(...)`；为确保 `407 Proxy Authentication Required` 自动回填凭据，建议在 `Web` 组件补上：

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

---

## 安全建议

- 生产环境**切勿**将长期有效或可复用的 Tailscale Auth Key 硬编码进客户端包；推荐在服务端校验用户登录后动态签发**单次有效、带受限 ACL Tag** 的短期 Auth Key。
- 本地代理严格监听 `127.0.0.1` 并强制校验每次启动生成的随机高熵凭据。

## 开源协议

MIT License，详见 [LICENSE](./LICENSE)。底层依赖 `tailscale.com/tsnet` 遵循 Tailscale Inc. 的 BSD-3-Clause 协议。
