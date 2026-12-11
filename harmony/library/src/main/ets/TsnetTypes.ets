// Pure ArkTS types, error taxonomy, and parsers for @tsnet/ohos
// (no HarmonyOS Kit imports so these run cleanly in local Hypium unit tests).

export type TsnetState = 'stopped' | 'connecting' | 'connected' | 'paused' | 'error';
export type TsnetRouteMode = 'tailnet_only' | 'all_traffic';
export type TsnetEventType = 'state_changed' | 'auth_url' | 'peers_updated' | 'health_changed';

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
  exitNode?: string;
  exitNodeAllowLanAccess?: boolean;
  stateEncryptionKeyBase64?: string;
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

export interface TsnetPeer {
  id: string;
  hostname: string;
  dnsName: string;
  tailnetIps: string[];
  online: boolean;
  direct: boolean;
  relay: string;
  exitNode: boolean;
}

export interface TsnetForwardInfo {
  id: string;
  targetAddr: string;
  localAddr: string;
  localHost: string;
  localPort: number;
}

export interface TsnetForwardHandle extends TsnetForwardInfo {
  close: () => Promise<void>;
}

/**
 * Public status snapshot broadcasted to UI listeners.
 * Intentionally omits proxyPassword so accidental logging or APM telemetry
 * of status objects can never leak loopback proxy credentials.
 */
export interface TsnetStatus {
  state: TsnetState;
  hostname: string;
  tailnetIp: string;
  tailnetIps: string[];
  magicDnsSuffix: string;
  authUrl: string;
  peers: TsnetPeer[];
  health: string[];
  forwards: TsnetForwardInfo[];
  httpProxyAddr: string;
  httpProxyHost: string;
  httpProxyPort: number;
  socks5ProxyAddr: string;
  socks5ProxyHost: string;
  socks5ProxyPort: number;
  proxyUsername: string;
  proxyRealm: string;
  lastError: string;
  running: boolean;
}

export interface ParsedStatusResult {
  status: TsnetStatus;
  proxyPassword: string;
}

export interface TsnetEvent {
  type: TsnetEventType;
  timestampMs: number;
  status: TsnetStatus | null;
  authUrl: string;
  peers: TsnetPeer[];
  health: string[];
}

export interface TsnetFetchRequest {
  method?: string;
  url: string;
  headers?: Record<string, string>;
  bodyBase64?: string;
  bodyText?: string;
  timeoutMs?: number;
  maxBodyBytes?: number;
}

export interface TsnetFetchResponse {
  statusCode: number;
  status: string;
  finalUrl: string;
  headers: Record<string, string>;
  bodyBase64: string;
  bodyText: string;
  truncated: boolean;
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
  fetch(requestJson: string): Promise<string>;
  openForward(targetAddr: string): Promise<string>;
  closeForward(forwardId: string): Promise<string>;
  clearState(stateDir?: string): Promise<string>;
  stop(): Promise<string>;
  setEventCallback?(callback: ((eventJson: string) => void) | null): void;
}

export interface TsnetProxyApplier {
  applyProxy(endpoint: ProxyEndpoint): void;
  clearProxy(): void;
}

interface RawPeer {
  id?: string;
  hostname?: string;
  dnsName?: string;
  tailnetIps?: string[];
  online?: boolean;
  direct?: boolean;
  relay?: string;
  exitNode?: boolean;
}

interface RawForward {
  id?: string;
  targetAddr?: string;
  localAddr?: string;
  localHost?: string;
  localPort?: number;
}

interface RawStatusData {
  state?: string;
  hostname?: string;
  tailnetIp?: string;
  tailnetIps?: string[];
  magicDnsSuffix?: string;
  authUrl?: string;
  peers?: RawPeer[];
  health?: string[];
  forwards?: RawForward[];
  httpProxyAddr?: string;
  socks5ProxyAddr?: string;
  proxyUsername?: string;
  proxyPassword?: string;
  proxyRealm?: string;
  lastError?: string;
}

interface RawFetchData {
  statusCode?: number;
  status?: string;
  finalUrl?: string;
  headers?: Record<string, string>;
  bodyBase64?: string;
  bodyText?: string;
  truncated?: boolean;
}

interface RawEventData {
  type?: string;
  timestampMs?: number;
  status?: RawStatusData;
  authUrl?: string;
  peers?: RawPeer[];
  health?: string[];
}

interface RawEnvelope<T> {
  ok?: boolean;
  code?: string;
  data?: T;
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
    peers: [],
    health: [],
    forwards: [],
    httpProxyAddr: '',
    httpProxyHost: '',
    httpProxyPort: 0,
    socks5ProxyAddr: '',
    socks5ProxyHost: '',
    socks5ProxyPort: 0,
    proxyUsername: '',
    proxyRealm: '',
    lastError: '',
    running: false,
  };
}

function clonePeers(src: TsnetPeer[]): TsnetPeer[] {
  const out: TsnetPeer[] = [];
  for (let i = 0; i < src.length; i++) {
    const p = src[i];
    const ips: string[] = [];
    for (let j = 0; j < p.tailnetIps.length; j++) {
      ips.push(p.tailnetIps[j]);
    }
    out.push({
      id: p.id,
      hostname: p.hostname,
      dnsName: p.dnsName,
      tailnetIps: ips,
      online: p.online,
      direct: p.direct,
      relay: p.relay,
      exitNode: p.exitNode,
    });
  }
  return out;
}

function cloneForwards(src: TsnetForwardInfo[]): TsnetForwardInfo[] {
  const out: TsnetForwardInfo[] = [];
  for (let i = 0; i < src.length; i++) {
    const f = src[i];
    out.push({
      id: f.id,
      targetAddr: f.targetAddr,
      localAddr: f.localAddr,
      localHost: f.localHost,
      localPort: f.localPort,
    });
  }
  return out;
}

export function cloneStatus(src: TsnetStatus): TsnetStatus {
  const ips: string[] = [];
  for (let i = 0; i < src.tailnetIps.length; i++) {
    ips.push(src.tailnetIps[i]);
  }
  const health: string[] = [];
  for (let i = 0; i < src.health.length; i++) {
    health.push(src.health[i]);
  }
  return {
    state: src.state,
    hostname: src.hostname,
    tailnetIp: src.tailnetIp,
    tailnetIps: ips,
    magicDnsSuffix: src.magicDnsSuffix,
    authUrl: src.authUrl,
    peers: clonePeers(src.peers),
    health: health,
    forwards: cloneForwards(src.forwards),
    httpProxyAddr: src.httpProxyAddr,
    httpProxyHost: src.httpProxyHost,
    httpProxyPort: src.httpProxyPort,
    socks5ProxyAddr: src.socks5ProxyAddr,
    socks5ProxyHost: src.socks5ProxyHost,
    socks5ProxyPort: src.socks5ProxyPort,
    proxyUsername: src.proxyUsername,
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

function parsePeersArray(raw: RawPeer[] | undefined): TsnetPeer[] {
  const out: TsnetPeer[] = [];
  if (!Array.isArray(raw)) {
    return out;
  }
  for (let i = 0; i < raw.length; i++) {
    const p = raw[i];
    if (!p) {
      continue;
    }
    const ips: string[] = [];
    if (Array.isArray(p.tailnetIps)) {
      for (let j = 0; j < p.tailnetIps.length; j++) {
        if (typeof p.tailnetIps[j] === 'string') {
          ips.push(p.tailnetIps[j]);
        }
      }
    }
    out.push({
      id: typeof p.id === 'string' ? p.id : '',
      hostname: typeof p.hostname === 'string' ? p.hostname : '',
      dnsName: typeof p.dnsName === 'string' ? p.dnsName : '',
      tailnetIps: ips,
      online: p.online === true,
      direct: p.direct === true,
      relay: typeof p.relay === 'string' ? p.relay : '',
      exitNode: p.exitNode === true,
    });
  }
  return out;
}

function parseStringArray(raw: string[] | undefined): string[] {
  const out: string[] = [];
  if (!Array.isArray(raw)) {
    return out;
  }
  for (let i = 0; i < raw.length; i++) {
    if (typeof raw[i] === 'string') {
      out.push(raw[i]);
    }
  }
  return out;
}

function parseForwardItem(raw: RawForward | undefined): TsnetForwardInfo {
  const localAddr = raw && typeof raw.localAddr === 'string' ? raw.localAddr : '';
  const hp = parseHostPort(localAddr);
  return {
    id: raw && typeof raw.id === 'string' ? raw.id : '',
    targetAddr: raw && typeof raw.targetAddr === 'string' ? raw.targetAddr : '',
    localAddr: localAddr,
    localHost: raw && typeof raw.localHost === 'string' && raw.localHost.length > 0 ? raw.localHost : hp.host,
    localPort: raw && typeof raw.localPort === 'number' && raw.localPort > 0 ? raw.localPort : hp.port,
  };
}

function parseForwardsArray(raw: RawForward[] | undefined): TsnetForwardInfo[] {
  const out: TsnetForwardInfo[] = [];
  if (!Array.isArray(raw)) {
    return out;
  }
  for (let i = 0; i < raw.length; i++) {
    const f = parseForwardItem(raw[i]);
    if (f.id.length > 0 && f.localPort > 0) {
      out.push(f);
    }
  }
  return out;
}

function parseRawStatusData(data: RawStatusData | undefined): ParsedStatusResult {
  if (!data) {
    return { status: createInitialStatus(), proxyPassword: '' };
  }
  const state = normalizeState(data.state);
  const httpAddr = typeof data.httpProxyAddr === 'string' ? data.httpProxyAddr : '';
  const httpHp = parseHostPort(httpAddr);
  const socksAddr = typeof data.socks5ProxyAddr === 'string' ? data.socks5ProxyAddr : '';
  const socksHp = parseHostPort(socksAddr);

  const status: TsnetStatus = {
    state: state,
    hostname: typeof data.hostname === 'string' ? data.hostname : '',
    tailnetIp: typeof data.tailnetIp === 'string' ? data.tailnetIp : '',
    tailnetIps: parseStringArray(data.tailnetIps),
    magicDnsSuffix: typeof data.magicDnsSuffix === 'string' ? data.magicDnsSuffix : '',
    authUrl: typeof data.authUrl === 'string' ? data.authUrl : '',
    peers: parsePeersArray(data.peers),
    health: parseStringArray(data.health),
    forwards: parseForwardsArray(data.forwards),
    httpProxyAddr: httpAddr,
    httpProxyHost: httpHp.host,
    httpProxyPort: httpHp.port,
    socks5ProxyAddr: socksAddr,
    socks5ProxyHost: socksHp.host,
    socks5ProxyPort: socksHp.port,
    proxyUsername: typeof data.proxyUsername === 'string' ? data.proxyUsername : '',
    proxyRealm: typeof data.proxyRealm === 'string' ? data.proxyRealm : '',
    lastError: typeof data.lastError === 'string' ? data.lastError : '',
    running: state === 'connected' || state === 'connecting' || httpHp.port > 0,
  };
  const password = typeof data.proxyPassword === 'string' ? data.proxyPassword : '';
  return { status: status, proxyPassword: password };
}

function unwrapEnvelope<T>(rawJson: string): T | undefined {
  let parsed: Object;
  try {
    parsed = JSON.parse(rawJson) as Object;
  } catch {
    throw new TsnetError('Invalid JSON envelope returned by native tsnet core', TsnetErrorCode.INVALID_ENVELOPE);
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    throw new TsnetError('Native tsnet core returned non-object envelope', TsnetErrorCode.INVALID_ENVELOPE);
  }
  const env = parsed as RawEnvelope<T>;
  if (env.ok !== true) {
    const msg = typeof env.error === 'string' && env.error.length > 0
      ? env.error
      : 'Native tsnet operation failed';
    throw new TsnetError(msg, normalizeErrorCode(env.code));
  }
  return env.data;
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
  if (opts.exitNode && opts.exitNode.trim().length > 0) {
    payload['exitNode'] = opts.exitNode.trim();
  }
  if (opts.exitNodeAllowLanAccess === true) {
    payload['exitNodeAllowLanAccess'] = true;
  }
  if (opts.stateEncryptionKeyBase64 && opts.stateEncryptionKeyBase64.trim().length > 0) {
    payload['stateEncryptionKeyBase64'] = opts.stateEncryptionKeyBase64.trim();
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

export function buildFetchRequestJson(req: TsnetFetchRequest): string {
  const url = req.url ? req.url.trim() : '';
  if (url.length === 0) {
    throw new TsnetError('fetch url is required', TsnetErrorCode.INVALID_ARGUMENT);
  }
  const payload: Record<string, Object> = {};
  payload['url'] = url;
  if (req.method && req.method.trim().length > 0) {
    payload['method'] = req.method.trim().toUpperCase();
  }
  if (req.headers && Object.keys(req.headers).length > 0) {
    payload['headers'] = req.headers;
  }
  if (req.bodyBase64 && req.bodyBase64.length > 0) {
    payload['bodyBase64'] = req.bodyBase64;
  } else if (req.bodyText && req.bodyText.length > 0) {
    payload['bodyText'] = req.bodyText;
  }
  if (req.timeoutMs !== undefined && req.timeoutMs > 0) {
    payload['timeoutMs'] = req.timeoutMs;
  }
  if (req.maxBodyBytes !== undefined && req.maxBodyBytes > 0) {
    payload['maxBodyBytes'] = req.maxBodyBytes;
  }
  return JSON.stringify(payload);
}

export function parseStatusEnvelopeWithSecrets(rawJson: string): ParsedStatusResult {
  const data = unwrapEnvelope<RawStatusData>(rawJson);
  return parseRawStatusData(data);
}

export function parseStatusEnvelope(rawJson: string): TsnetStatus {
  return parseStatusEnvelopeWithSecrets(rawJson).status;
}

export function parseFetchEnvelope(rawJson: string): TsnetFetchResponse {
  const data = unwrapEnvelope<RawFetchData>(rawJson);
  const headers: Record<string, string> = {};
  if (data && data.headers && typeof data.headers === 'object') {
    const keys = Object.keys(data.headers);
    for (let i = 0; i < keys.length; i++) {
      const k = keys[i];
      const v = data.headers[k];
      if (typeof v === 'string') {
        headers[k] = v;
      }
    }
  }
  return {
    statusCode: data && typeof data.statusCode === 'number' ? data.statusCode : 0,
    status: data && typeof data.status === 'string' ? data.status : '',
    finalUrl: data && typeof data.finalUrl === 'string' ? data.finalUrl : '',
    headers: headers,
    bodyBase64: data && typeof data.bodyBase64 === 'string' ? data.bodyBase64 : '',
    bodyText: data && typeof data.bodyText === 'string' ? data.bodyText : '',
    truncated: data !== undefined && data.truncated === true,
  };
}

export function parseForwardEnvelope(rawJson: string): TsnetForwardInfo {
  const data = unwrapEnvelope<RawForward>(rawJson);
  const fwd = parseForwardItem(data);
  if (fwd.id.length === 0 || fwd.localPort <= 0) {
    throw new TsnetError('Invalid port forward response from native tsnet core', TsnetErrorCode.INVALID_ENVELOPE);
  }
  return fwd;
}

export function parseEventJson(rawJson: string): TsnetEvent | null {
  let parsed: Object;
  try {
    parsed = JSON.parse(rawJson) as Object;
  } catch {
    return null;
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    return null;
  }
  const ev = parsed as RawEventData;
  const t = ev.type;
  if (t !== 'state_changed' && t !== 'auth_url' && t !== 'peers_updated' && t !== 'health_changed') {
    return null;
  }
  return {
    type: t,
    timestampMs: typeof ev.timestampMs === 'number' ? ev.timestampMs : 0,
    status: ev.status ? parseRawStatusData(ev.status).status : null,
    authUrl: typeof ev.authUrl === 'string' ? ev.authUrl : '',
    peers: parsePeersArray(ev.peers),
    health: parseStringArray(ev.health),
  };
}
