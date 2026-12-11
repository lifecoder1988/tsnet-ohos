// Pure ArkTS types and parsers for @tsnet/ohos (no HarmonyOS Kit imports so
// these run cleanly in local Hypium unit tests without device mocks).

export type TsnetState = 'stopped' | 'connecting' | 'connected' | 'error';
export type TsnetRouteMode = 'tailnet_only' | 'all_traffic';

export interface TsnetStartOptions {
  stateDir: string;
  hostname: string;
  authKey?: string;
  controlUrl?: string;
  ephemeral?: boolean;
  routeMode?: TsnetRouteMode;
  routeSuffixes?: string[];
  routeOverrides?: Record<string, string>;
  enableSocks5?: boolean;
}

export interface TsnetStatus {
  state: TsnetState;
  hostname: string;
  tailnetIp: string;
  tailnetIps: string[];
  magicDnsSuffix: string;
  httpProxyAddr: string;
  httpProxyHost: string;
  httpProxyPort: number;
  socks5ProxyAddr: string;
  socks5ProxyHost: string;
  socks5ProxyPort: number;
  proxyUsername: string;
  proxyPassword: string;
  lastError: string;
  running: boolean;
}

export interface ProxyEndpoint {
  host: string;
  port: number;
  username: string;
  password: string;
}

export interface ParsedHostPort {
  host: string;
  port: number;
}

export interface TsnetNativeBridge {
  start(configJson: string): Promise<string>;
  status(): Promise<string>;
  notifyNetworkChange(): Promise<string>;
  pause(): Promise<string>;
  resume(): Promise<string>;
  clearState(): Promise<string>;
  stop(): Promise<string>;
}

export interface TsnetProxyApplier {
  applyProxy(endpoint: ProxyEndpoint): void;
  clearProxy(): void;
}

interface RawStatusData {
  state?: string;
  hostname?: string;
  tailnetIp?: string;
  tailnetIps?: string[];
  magicDnsSuffix?: string;
  httpProxyAddr?: string;
  socks5ProxyAddr?: string;
  proxyUsername?: string;
  proxyPassword?: string;
  lastError?: string;
}

interface RawEnvelope {
  ok?: boolean;
  data?: RawStatusData;
  error?: string;
}

export class TsnetError extends Error {
  constructor(message: string) {
    super(message);
    this.name = 'TsnetError';
  }
}

export function createInitialStatus(): TsnetStatus {
  return {
    state: 'stopped',
    hostname: '',
    tailnetIp: '',
    tailnetIps: [],
    magicDnsSuffix: '',
    httpProxyAddr: '',
    httpProxyHost: '',
    httpProxyPort: 0,
    socks5ProxyAddr: '',
    socks5ProxyHost: '',
    socks5ProxyPort: 0,
    proxyUsername: '',
    proxyPassword: '',
    lastError: '',
    running: false,
  };
}

export function cloneStatus(src: TsnetStatus): TsnetStatus {
  const ips: string[] = [];
  for (let i = 0; i < src.tailnetIps.length; i++) {
    ips.push(src.tailnetIps[i]);
  }
  return {
    state: src.state,
    hostname: src.hostname,
    tailnetIp: src.tailnetIp,
    tailnetIps: ips,
    magicDnsSuffix: src.magicDnsSuffix,
    httpProxyAddr: src.httpProxyAddr,
    httpProxyHost: src.httpProxyHost,
    httpProxyPort: src.httpProxyPort,
    socks5ProxyAddr: src.socks5ProxyAddr,
    socks5ProxyHost: src.socks5ProxyHost,
    socks5ProxyPort: src.socks5ProxyPort,
    proxyUsername: src.proxyUsername,
    proxyPassword: src.proxyPassword,
    lastError: src.lastError,
    running: src.running,
  };
}

export function parseHostPort(addr: string): ParsedHostPort {
  const trimmed = addr.trim();
  const sep = trimmed.lastIndexOf(':');
  if (sep <= 0 || sep >= trimmed.length - 1) {
    return { host: '', port: 0 };
  }
  const host = trimmed.substring(0, sep).trim();
  const portText = trimmed.substring(sep + 1).trim();
  if (!/^\d{1,5}$/.test(portText)) {
    return { host: '', port: 0 };
  }
  const port = Number(portText);
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    return { host: '', port: 0 };
  }
  return { host, port };
}

function normalizeState(raw: string | undefined): TsnetState {
  if (raw === 'stopped' || raw === 'connecting' || raw === 'connected' || raw === 'error') {
    return raw;
  }
  return 'stopped';
}

export function buildStartConfigJson(opts: TsnetStartOptions): string {
  const payload: Record<string, Object> = {};
  payload['stateDir'] = opts.stateDir;
  payload['hostname'] = opts.hostname;
  if (opts.authKey && opts.authKey.trim().length > 0) {
    payload['authKey'] = opts.authKey.trim();
  }
  if (opts.controlUrl && opts.controlUrl.trim().length > 0) {
    payload['controlUrl'] = opts.controlUrl.trim();
  }
  if (opts.ephemeral === true) {
    payload['ephemeral'] = true;
  }
  if (opts.routeMode) {
    payload['routeMode'] = opts.routeMode;
  }
  if (opts.routeSuffixes && opts.routeSuffixes.length > 0) {
    payload['routeSuffixes'] = opts.routeSuffixes;
  }
  if (opts.routeOverrides) {
    payload['routeOverrides'] = opts.routeOverrides;
  }
  if (opts.enableSocks5 !== undefined) {
    payload['enableSocks5'] = opts.enableSocks5;
  }
  return JSON.stringify(payload);
}

export function parseStatusEnvelope(rawJson: string): TsnetStatus {
  let env: RawEnvelope;
  try {
    env = JSON.parse(rawJson) as RawEnvelope;
  } catch {
    throw new TsnetError('Invalid JSON envelope returned by native tsnet core');
  }
  if (!env || env.ok !== true) {
    const msg = env && typeof env.error === 'string' && env.error.length > 0
      ? env.error
      : 'Native tsnet operation failed';
    throw new TsnetError(msg);
  }
  const data = env.data;
  if (!data) {
    return createInitialStatus();
  }
  const httpAddr = typeof data.httpProxyAddr === 'string' ? data.httpProxyAddr : '';
  const httpHp = parseHostPort(httpAddr);
  const socksAddr = typeof data.socks5ProxyAddr === 'string' ? data.socks5ProxyAddr : '';
  const socksHp = parseHostPort(socksAddr);
  const ips: string[] = [];
  if (Array.isArray(data.tailnetIps)) {
    for (let i = 0; i < data.tailnetIps.length; i++) {
      if (typeof data.tailnetIps[i] === 'string') {
        ips.push(data.tailnetIps[i]);
      }
    }
  }
  return {
    state: normalizeState(data.state),
    hostname: typeof data.hostname === 'string' ? data.hostname : '',
    tailnetIp: typeof data.tailnetIp === 'string' ? data.tailnetIp : '',
    tailnetIps: ips,
    magicDnsSuffix: typeof data.magicDnsSuffix === 'string' ? data.magicDnsSuffix : '',
    httpProxyAddr: httpAddr,
    httpProxyHost: httpHp.host,
    httpProxyPort: httpHp.port,
    socks5ProxyAddr: socksAddr,
    socks5ProxyHost: socksHp.host,
    socks5ProxyPort: socksHp.port,
    proxyUsername: typeof data.proxyUsername === 'string' ? data.proxyUsername : '',
    proxyPassword: typeof data.proxyPassword === 'string' ? data.proxyPassword : '',
    lastError: typeof data.lastError === 'string' ? data.lastError : '',
    running: httpHp.port > 0,
  };
}
