// Pure ArkTS types, error taxonomy, and parsers for @tsnet/ohos
// (no HarmonyOS Kit imports so these run cleanly in local Hypium unit tests).

export type TsnetState = 'stopped' | 'connecting' | 'connected' | 'paused' | 'error';
export type TsnetRouteMode = 'tailnet_only' | 'all_traffic';

export enum TsnetErrorCode {
  INVALID_ARGUMENT = 'INVALID_ARGUMENT',
  INVALID_ENVELOPE = 'INVALID_ENVELOPE',
  NATIVE_FAILURE = 'NATIVE_FAILURE',
  NOT_STARTED = 'NOT_STARTED',
  TIMEOUT = 'TIMEOUT',
  CANCELLED = 'CANCELLED',
  PAUSED = 'PAUSED',
  INTERNAL_PANIC = 'INTERNAL_PANIC',
}

export interface TsnetStartOptions {
  stateDir: string;
  hostname: string;
  authKey?: string;
  controlUrl?: string;
  ephemeral?: boolean;
  routeMode?: TsnetRouteMode;
  routeSuffixes?: string[];
  routeCidrs?: string[];
  routeOverrides?: Record<string, string>;
  enableSocks5?: boolean;
  startTimeoutMs?: number;
  dialTimeoutMs?: number;
  maxConnections?: number;
  customRootCaPem?: string;
  allowInsecureControlUrl?: boolean;
}

export interface TsnetStatus {
  state: TsnetState;
  hostname: string;
  tailnetIp: string;
  tailnetIps: string[];
  magicDnsSuffix: string;
  authUrl: string;
  httpProxyAddr: string;
  httpProxyHost: string;
  httpProxyPort: number;
  socks5ProxyAddr: string;
  socks5ProxyHost: string;
  socks5ProxyPort: number;
  proxyUsername: string;
  proxyPassword: string;
  proxyRealm: string;
  lastError: string;
  running: boolean;
}

export interface ProxyEndpoint {
  host: string;
  port: number;
  username: string;
  password: string;
  realm: string;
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
  clearState(stateDir?: string): Promise<string>;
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
  authUrl?: string;
  httpProxyAddr?: string;
  socks5ProxyAddr?: string;
  proxyUsername?: string;
  proxyPassword?: string;
  proxyRealm?: string;
  lastError?: string;
}

interface RawEnvelope {
  ok?: boolean;
  code?: string;
  data?: RawStatusData;
  error?: string;
}

interface CodedErrorLike {
  code?: number | string;
  message?: string;
}

export class TsnetError extends Error {
  readonly code: TsnetErrorCode;

  constructor(message: string, code: TsnetErrorCode = TsnetErrorCode.NATIVE_FAILURE) {
    super(message);
    this.name = 'TsnetError';
    this.code = code;
  }
}

export function formatTsnetError(err: Object | null | undefined): string {
  if (err === null || err === undefined) {
    return 'Unknown error';
  }
  if (err instanceof TsnetError) {
    return '[' + err.code + '] ' + err.message;
  }
  if (err instanceof Error) {
    return err.message.length > 0 ? err.message : err.name;
  }
  if (typeof err === 'string') {
    return err;
  }
  const obj = err as CodedErrorLike;
  const hasCode = obj.code !== undefined && obj.code !== null;
  const hasMsg = typeof obj.message === 'string' && obj.message.length > 0;
  if (hasCode && hasMsg) {
    return '[' + String(obj.code) + '] ' + obj.message;
  }
  if (hasMsg) {
    return obj.message as string;
  }
  if (hasCode) {
    return 'Error code ' + String(obj.code);
  }
  return String(err);
}

export function createInitialStatus(): TsnetStatus {
  return {
    state: 'stopped',
    hostname: '',
    tailnetIp: '',
    tailnetIps: [],
    magicDnsSuffix: '',
    authUrl: '',
    httpProxyAddr: '',
    httpProxyHost: '',
    httpProxyPort: 0,
    socks5ProxyAddr: '',
    socks5ProxyHost: '',
    socks5ProxyPort: 0,
    proxyUsername: '',
    proxyPassword: '',
    proxyRealm: '',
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
    authUrl: src.authUrl,
    httpProxyAddr: src.httpProxyAddr,
    httpProxyHost: src.httpProxyHost,
    httpProxyPort: src.httpProxyPort,
    socks5ProxyAddr: src.socks5ProxyAddr,
    socks5ProxyHost: src.socks5ProxyHost,
    socks5ProxyPort: src.socks5ProxyPort,
    proxyUsername: src.proxyUsername,
    proxyPassword: src.proxyPassword,
    proxyRealm: src.proxyRealm,
    lastError: src.lastError,
    running: src.running,
  };
}

export function parseHostPort(addr: string): ParsedHostPort {
  const trimmed = addr.trim();
  if (trimmed.length === 0) {
    return { host: '', port: 0 };
  }

  let host = '';
  let portText = '';
  if (trimmed.startsWith('[')) {
    const closeIdx = trimmed.indexOf(']');
    if (closeIdx <= 1 || closeIdx + 2 > trimmed.length || trimmed.charAt(closeIdx + 1) !== ':') {
      return { host: '', port: 0 };
    }
    host = trimmed.substring(1, closeIdx).trim();
    portText = trimmed.substring(closeIdx + 2).trim();
  } else {
    const firstColon = trimmed.indexOf(':');
    const lastColon = trimmed.lastIndexOf(':');
    if (firstColon <= 0 || firstColon !== lastColon || lastColon >= trimmed.length - 1) {
      return { host: '', port: 0 };
    }
    host = trimmed.substring(0, lastColon).trim();
    portText = trimmed.substring(lastColon + 1).trim();
  }

  if (host.length === 0 || !/^\d{1,5}$/.test(portText)) {
    return { host: '', port: 0 };
  }
  const port = Number(portText);
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    return { host: '', port: 0 };
  }
  return { host, port };
}

function normalizeState(raw: string | undefined): TsnetState {
  if (
    raw === 'stopped' ||
    raw === 'connecting' ||
    raw === 'connected' ||
    raw === 'paused' ||
    raw === 'error'
  ) {
    return raw;
  }
  return 'stopped';
}

function normalizeErrorCode(raw: string | undefined): TsnetErrorCode {
  switch (raw) {
    case 'INVALID_ARGUMENT':
      return TsnetErrorCode.INVALID_ARGUMENT;
    case 'INVALID_ENVELOPE':
      return TsnetErrorCode.INVALID_ENVELOPE;
    case 'NOT_STARTED':
      return TsnetErrorCode.NOT_STARTED;
    case 'TIMEOUT':
      return TsnetErrorCode.TIMEOUT;
    case 'CANCELLED':
      return TsnetErrorCode.CANCELLED;
    case 'PAUSED':
      return TsnetErrorCode.PAUSED;
    case 'INTERNAL_PANIC':
      return TsnetErrorCode.INTERNAL_PANIC;
    default:
      return TsnetErrorCode.NATIVE_FAILURE;
  }
}

export function buildStartConfigJson(opts: TsnetStartOptions): string {
  const stateDir = opts.stateDir ? opts.stateDir.trim() : '';
  if (stateDir.length === 0) {
    throw new TsnetError('stateDir is required', TsnetErrorCode.INVALID_ARGUMENT);
  }
  const hostname = opts.hostname ? opts.hostname.trim() : '';
  const payload: Record<string, Object> = {};
  payload['stateDir'] = stateDir;
  payload['hostname'] = hostname.length > 0 ? hostname : 'ohos-tsnet';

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
  if (opts.routeCidrs && opts.routeCidrs.length > 0) {
    payload['routeCidrs'] = opts.routeCidrs;
  }
  if (opts.routeOverrides && Object.keys(opts.routeOverrides).length > 0) {
    payload['routeOverrides'] = opts.routeOverrides;
  }
  if (opts.enableSocks5 !== undefined) {
    payload['enableSocks5'] = opts.enableSocks5;
  }
  if (opts.startTimeoutMs !== undefined && opts.startTimeoutMs > 0) {
    payload['startTimeoutMs'] = opts.startTimeoutMs;
  }
  if (opts.dialTimeoutMs !== undefined && opts.dialTimeoutMs > 0) {
    payload['dialTimeoutMs'] = opts.dialTimeoutMs;
  }
  if (opts.maxConnections !== undefined && opts.maxConnections > 0) {
    payload['maxConnections'] = opts.maxConnections;
  }
  if (opts.customRootCaPem && opts.customRootCaPem.trim().length > 0) {
    payload['customRootCaPem'] = opts.customRootCaPem.trim();
  }
  if (opts.allowInsecureControlUrl === true) {
    payload['allowInsecureControlUrl'] = true;
  }
  return JSON.stringify(payload);
}

export function parseStatusEnvelope(rawJson: string): TsnetStatus {
  let parsed: Object;
  try {
    parsed = JSON.parse(rawJson) as Object;
  } catch {
    throw new TsnetError('Invalid JSON envelope returned by native tsnet core', TsnetErrorCode.INVALID_ENVELOPE);
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    throw new TsnetError('Native tsnet core returned non-object envelope', TsnetErrorCode.INVALID_ENVELOPE);
  }
  const env = parsed as RawEnvelope;
  if (env.ok !== true) {
    const msg = typeof env.error === 'string' && env.error.length > 0
      ? env.error
      : 'Native tsnet operation failed';
    throw new TsnetError(msg, normalizeErrorCode(env.code));
  }
  const data = env.data;
  if (!data) {
    return createInitialStatus();
  }
  const state = normalizeState(data.state);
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
    state: state,
    hostname: typeof data.hostname === 'string' ? data.hostname : '',
    tailnetIp: typeof data.tailnetIp === 'string' ? data.tailnetIp : '',
    tailnetIps: ips,
    magicDnsSuffix: typeof data.magicDnsSuffix === 'string' ? data.magicDnsSuffix : '',
    authUrl: typeof data.authUrl === 'string' ? data.authUrl : '',
    httpProxyAddr: httpAddr,
    httpProxyHost: httpHp.host,
    httpProxyPort: httpHp.port,
    socks5ProxyAddr: socksAddr,
    socks5ProxyHost: socksHp.host,
    socks5ProxyPort: socksHp.port,
    proxyUsername: typeof data.proxyUsername === 'string' ? data.proxyUsername : '',
    proxyPassword: typeof data.proxyPassword === 'string' ? data.proxyPassword : '',
    proxyRealm: typeof data.proxyRealm === 'string' ? data.proxyRealm : '',
    lastError: typeof data.lastError === 'string' ? data.lastError : '',
    running: state === 'connected' || state === 'connecting' || httpHp.port > 0,
  };
}
