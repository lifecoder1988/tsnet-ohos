# tsnet-ohos

[![CI](https://github.com/lifecoder1988/tsnet-ohos/actions/workflows/ci.yml/badge.svg)](https://github.com/lifecoder1988/tsnet-ohos/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**简体中文** | [English](README.md)

**面向 HarmonyOS NEXT（OpenHarmony）的嵌入式用户态 Tailscale（`tsnet`）方案——零系统 VPN 权限、无需魔改 Go 编译器。**

`tsnet-ohos` 允许任意 HarmonyOS NEXT Stage 模型应用在进程内直接接入 [Tailscale](https://tailscale.com) 或自建 [Headscale](https://github.com/juanfont/headscale) 组网（基于 WireGuard + gVisor 用户态协议栈），并在 `127.0.0.1` 上暴露带每次启动随机高熵鉴权与随机 Realm 的 **HTTP CONNECT** 和 **SOCKS5** 本地代理。

---

## 为什么需要 `tsnet-ohos`？

在 HarmonyOS NEXT 应用沙箱内直接运行官方 Go + `tailscale.com/tsnet` 会遇到四个典型底层障碍，`tsnet-ohos` 在不修改 Go 编译器的前提下将它们全部工程化解决：

| HarmonyOS NEXT 限制 | 根因 | `tsnet-ohos` 解法 |
| --- | --- | --- |
| `ld-musl` 拒载 Go `c-shared` `.so` | `GOOS=linux -buildmode=c-shared` 生成 `initial-exec TLS`（`R_AARCH64_TLS_TPREL64` / `R_X86_64_TPOFF64`） | 使用 `GOOS=android -tags ohos,netgo,ts_omit_*` 交叉编译、版本脚本仅导出 `tsnet_*`、通过 `liblog.a` 桥接脱敏 HiLog，并由 `llvm-readelf` 强制门禁校验 |
| TLS 报 `x509: unknown authority` | 鸿蒙 SELinux 禁止应用 UID 对 `/etc/ssl/certs` 执行 `opendir` | `ohoscompat.LoadSystemCerts` 直接读取 `/etc/ssl/certs/cacert.pem` 并通过 `x509.SetFallbackRoots` 幂等注入 |
| `netlinkrib: permission denied` | SELinux 拦截 `NETLINK_ROUTE`；且 `GOOS=android` 下 `netmon` 默认 10 分钟轮询 | `ohoscompat.RegisterNetmonFallback` 通过零发包 UDP 路由探测源 IP，并在 `NotifyNetworkChange()` 时实时调用 `netmon.InjectEvent()` |
| `/data/local/tmp` 不可写与挂起端口回收 | 应用沙箱无法访问 `/data/local/tmp`，且后台挂起时本地端口可能被系统回收或同机抢占 | `PrepareSandboxEnv` 在校验后的 `stateDir` 内创建临时/缓存目录；`Pause()` 摘除并关闭回环监听；`Resume()` 重建并自动轮换 192-bit 凭据与随机 Realm |

---

## 架构概览

```text
HarmonyOS NEXT 应用（ArkTS / Stage 模型，API 12+）
 ├── @kit.NetworkKit (http.createHttp) / @kit.ArkWeb (Web)
 ├── @tsnet/ohos HAR
 │    ├── TsnetClient        （串行生命周期状态机、paused 态、退后台宽限期、结构化错误码）
 │    ├── HarmonyAppProxy    （setAppHttpProxy + ArkWeb 安全鉴权助手 + NetConnection 监听）
 │    └── NativeTsnetBridge  （纯 C11 N-API 的强类型封装）
 └── libtsnet_ohos_napi.so   （纯 C11 N-API：独立有界工作线程 + TSFN，零 libc++_shared.so 依赖）
      └── libtsnet_ohos.so   （Go c-shared，启用 ts_omit_* 裁剪，仅导出 tsnet_* 符号）
           ├── go/capi       （代际串行控制器 + 全局 panic 恢复 + 敏感信息脱敏 HiLog）
           ├── go/engine     （tsnet 节点、鉴权 HTTP CONNECT/SOCKS5 代理、防 SSRF 拨号器）
           └── go/ohoscompat （可独立复用的鸿蒙 CA、netmon、DNS 与沙箱兼容层）
```

### 核心特性

- **零系统 VPN 权限**：仅需 `ohos.permission.INTERNET` 与 `ohos.permission.GET_NETWORK_INFO`（已在 `@tsnet/ohos` HAR 清单中声明），与系统 VPN 完美共存。
- **极致瘦身与安全加固**：纯 C11 N-API 桥接（彻底去除 1.2 MB `libc++_shared.so`、无 `_Unwind_*` 导出污染、无宿主机 `DT_RUNPATH` 泄漏）；默认开启 `ts_omit_logtail`（不向 `log.tailscale.com` 外发日志）及桌面/服务端裁剪标签；启用 Full RELRO / NX / Stack Protector 与移动端 `GOMEMLIMIT`/`GOGC` 收敛。
- **纵深防御本地代理**：严格绑定 `127.0.0.1:0`，192-bit 随机密码 + 每次启动/恢复轮换随机 HTTP `realm`，常量时间比对，DNS 解析后拦截回环/保留网段/自代理递归 SSRF，完整 RFC 9110 Hop-by-Hop 头清理及连接并发限流与优雅关闭。
- **确定性分流路由**：支持 `tailnet_only`（`*.ts.net`、当前 MagicDNS 后缀、`100.64.0.0/10`、`fd7a:115c:a1e0::/48`、`routeCidrs`、`routeSuffixes`、最长后缀优先的 `routeOverrides`）与 `all_traffic`。
- **支持 Headscale 与自定义 CA**：支持 `controlUrl`（默认强制 HTTPS）、`customRootCaPem` 与交互登录 `authUrl` 透出。

---

## 能力边界与已知限制

| 协议 / 能力 | 支持状态 | 说明 |
| --- | --- | --- |
| `@kit.NetworkKit`（`http.createHttp`） | ✅ 支持 | 传入 `usingProxy: proxy.toHttpProxy() ?? true` |
| `@kit.ArkWeb`（`Web` 组件 HTTPS/H5） | ✅ 支持 | 必须使用 `proxy.handleArkWebHttpAuth()` + `isBlockedLoopbackUrl()` |
| `wss://` WebSocket（经 CONNECT） | ⚠️ 部分支持 | 需客户端支持带 Basic 鉴权的 HTTP 代理 |
| `ws://` 明文 WebSocket / UDP / QUIC / HTTP3 | ❌ 暂不支持 | 当前本地代理仅支持 TCP CONNECT（暂未实现 SOCKS5 UDP ASSOCIATE） |
| 原生 `TCPSocket` / `UDPSocket` / 三方 C++ SDK | ⚠️ 需显式配置 | 不受 `setAppHttpProxy` 影响，需自行指向本地 SOCKS5 / HTTP CONNECT 端点 |
| Subnet Router 内网网段 | ✅ 支持 | 在 `TsnetStartOptions` 中配置 `routeCidrs` |
| Exit Node 出口节点 | ❌ 暂未支持 | `all_traffic` 仅走 `tsnet` 拨号，未设置远端 Exit Node |
| `x86_64` OpenHarmony 模拟器 | ⚠️ 实验性 | `GOOS=android` amd64 TLS 槽位假设与 musl 存在差异，生产目标以真机 `arm64-v8a` 为准 |

---

## 仓库目录结构

```text
tsnet-ohos/
├── go/
│   ├── ohoscompat/     # 可独立复用的鸿蒙 CA、netmon、DNS 与沙箱兼容层
│   ├── engine/         # 嵌入式 tsnet 引擎、确定性路由、HTTP CONNECT 与 SOCKS5 代理
│   └── capi/           # 代际串行控制器、CGO ABI、脱敏 HiLog 桥接与符号导出表
├── harmony/
│   ├── library/        # @tsnet/ohos HAR（ArkTS SDK + 纯 C11 N-API + Hypium 单测）
│   └── entry/          # HarmonyOS NEXT 最小 Demo HAP
├── scripts/
│   ├── build-ohos.ps1  # Windows 交叉编译 + ELF 重定位/SONAME 门禁
│   ├── build-ohos.sh   # macOS/Linux 交叉编译 + ELF 门禁
│   ├── verify.ps1      # Windows 全链路验证（Go + NDK + Hypium + Release HAR/ELF 验收）
│   └── verify.sh       # macOS/Linux 全链路验证
├── SECURITY.md
└── THIRD_PARTY_LICENSES.md
```

---

## 快速开始

### 环境依赖

1. **Go 1.27+**（或 Go 1.24+ 开启 `GOTOOLCHAIN=auto`；上游 `tailscale.com v1.106.4` 要求 Go `1.27.4`）
2. **DevEco Studio** 或 **HarmonyOS Command Line Tools**（含 OpenHarmony NDK、`ohpm` 与 `hvigorw`；HAR 兼容 HarmonyOS `5.0.0(12)`+）

### 1. 一键编译与全链路验证

**Windows（PowerShell）：**

```powershell
powershell -ExecutionPolicy Bypass -File scripts/verify.ps1
```

**macOS / Linux：**

```sh
./scripts/verify.sh
```

验证脚本将依次执行：Go `vet` + 单测 → 交叉编译 `arm64-v8a` / `x86_64` `libtsnet_ohos.so` → `ohpm` 安装与 Hypium 单测 → Release `@tsnet/ohos` HAR & Debug Demo HAP 构建 → `llvm-readelf` 与 HAR 解包门禁（校验 `DT_SONAME`、`DT_NEEDED`、零 TLS 重定位、无 `libc++_shared.so`、无宿主机 `RUNPATH`、导出符号未混淆）。

### 2. 在鸿蒙应用中集成 `@tsnet/ohos`

```ts
import { common } from '@kit.AbilityKit';
import { HarmonyAppProxy, NativeTsnetBridge, TsnetClient } from '@tsnet/ohos';

export async function startTailnet(context: common.UIAbilityContext): Promise<void> {
  const appCtx = context.getApplicationContext();
  const proxy = new HarmonyAppProxy();
  const tsnet = new TsnetClient(new NativeTsnetBridge(), proxy);

  // Wi-Fi <-> 5G 切换时触发 netmon.InjectEvent() 立即恢复隧道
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

### 3. 配合 `http.createHttp()` 与 `ArkWeb` 使用（安全鉴权范式）

- **`@kit.NetworkKit`（`http.createHttp`）**：在 `HttpRequestOptions` 中传入 `usingProxy: proxy.toHttpProxy() ?? true`（未连接时回退系统代理）。
- **`@kit.ArkWeb`（`Web` 组件）**：**严禁**使用 `event.host === '127.0.0.1' || event.realm === ...` 宽泛匹配（容易被恶意网页 401 伪造 Realm 窃取代理凭据）。请始终调用 SDK 内置的 `proxy.handleArkWebHttpAuth(...)`（同时校验 `host` 与每次启动随机 `realm`）并配合 `onLoadIntercept` 拦截回环地址访问：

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

### 4. `UIAbility` 生命周期接入

建议使用退后台宽限期（如 `schedulePause(20000)`），避免短时切去微信复制密钥或浏览器 OAuth 时误断长连接；并在 `async onDestroy()` 中完整清理网络监听与引擎：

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

## 独立复用 `go/ohoscompat`

如果你只需要在自己的 HarmonyOS NEXT Go `c-shared` 动态库中解决 CA 证书、`netmon` 与沙箱环境问题，可直接导入 `ohoscompat`（嵌套 Go 模块发版标签遵循 `go/vX.Y.Z` 规范）：

```go
import "github.com/lifecoder1988/tsnet-ohos/go/ohoscompat"

func init() {
    ohoscompat.Init() // 幂等调用：加载 cacert.pem 并注册 netmon 兜底
}
```

---

## 安全与开源协议

- 安全模型与漏洞上报请查阅 [SECURITY.md](SECURITY.md)。
- 本项目源码采用 [MIT License](LICENSE) 开源。
- 预编译二进制产物静态链接了 Tailscale（BSD-3-Clause）、gVisor（Apache-2.0）、WireGuard-Go（MIT）与 Go 标准库，完整第三方许可声明见 [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md)。
