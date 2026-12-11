import {
  buildFetchRequestJson,
  buildStartConfigJson,
  cloneStatus,
  createInitialStatus,
  formatTsnetError,
  ParsedStatusResult,
  parseEventJson,
  parseFetchEnvelope,
  parseForwardEnvelope,
  parseStatusEnvelopeWithSecrets,
  ProxyEndpoint,
  TsnetError,
  TsnetErrorCode,
  TsnetEvent,
  TsnetFetchRequest,
  TsnetFetchResponse,
  TsnetForwardHandle,
  TsnetNativeBridge,
  TsnetProxyApplier,
  TsnetStartOptions,
  TsnetStatus,
} from './TsnetTypes';

export class TsnetClient {
  private readonly bridge: TsnetNativeBridge;
  private readonly proxyApplier: TsnetProxyApplier | null;
  private readonly listeners: Set<(status: TsnetStatus) => void> = new Set();
  private readonly eventListeners: Set<(event: TsnetEvent) => void> = new Set();

  private status: TsnetStatus = createInitialStatus();
  // Kept private so broadcasted TsnetStatus snapshots never expose the 192-bit proxy password.
  private proxyPassword: string = '';
  private sessionActive: boolean = false;
  private eventHookAttached: boolean = false;
  private lastStateDir: string = '';
  private opChain: Promise<void> = Promise.resolve();
  private generation: number = 0;
  private pauseTimer: number = -1;

  constructor(bridge: TsnetNativeBridge, proxyApplier: TsnetProxyApplier | null = null) {
    this.bridge = bridge;
    this.proxyApplier = proxyApplier;
    this.attachEventHook();
  }

  currentStatus(): TsnetStatus {
    return cloneStatus(this.status);
  }

  currentHttpProxy(): ProxyEndpoint | null {
    if (
      this.status.state !== 'connected' ||
      this.status.httpProxyHost.length === 0 ||
      this.status.httpProxyPort <= 0 ||
      this.proxyPassword.length === 0
    ) {
      return null;
    }
    return {
      host: this.status.httpProxyHost,
      port: this.status.httpProxyPort,
      username: this.status.proxyUsername,
      password: this.proxyPassword,
      realm: this.status.proxyRealm,
    };
  }

  currentSocks5Proxy(): ProxyEndpoint | null {
    if (
      this.status.state !== 'connected' ||
      this.status.socks5ProxyHost.length === 0 ||
      this.status.socks5ProxyPort <= 0 ||
      this.proxyPassword.length === 0
    ) {
      return null;
    }
    return {
      host: this.status.socks5ProxyHost,
      port: this.status.socks5ProxyPort,
      username: this.status.proxyUsername,
      password: this.proxyPassword,
      realm: this.status.proxyRealm,
    };
  }

  subscribe(listener: (status: TsnetStatus) => void): () => void {
    this.attachEventHook();
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  /**
   * Subscribes to real-time push events emitted from Go's IPN bus over N-API TSFN
   * (state_changed, auth_url, peers_updated, health_changed).
   */
  onEvent(listener: (event: TsnetEvent) => void): () => void {
    this.attachEventHook();
    this.eventListeners.add(listener);
    return () => {
      this.eventListeners.delete(listener);
    };
  }

  schedulePause(delayMs: number = 20000): void {
    this.cancelScheduledPause();
    if (!this.sessionActive || this.status.state === 'paused' || this.status.state === 'stopped') {
      return;
    }
    const safeDelay = delayMs > 0 ? delayMs : 0;
    this.pauseTimer = setTimeout(() => {
      this.pauseTimer = -1;
      this.pause().catch(() => {});
    }, safeDelay);
  }

  cancelScheduledPause(): void {
    if (this.pauseTimer >= 0) {
      clearTimeout(this.pauseTimer);
      this.pauseTimer = -1;
    }
  }

  async start(options: TsnetStartOptions): Promise<TsnetStatus> {
    this.cancelScheduledPause();
    this.attachEventHook();
    const cfg = buildStartConfigJson(options);
    const dir = options.stateDir.trim();
    const opGen = ++this.generation;

    return this.enqueue<TsnetStatus>(async (): Promise<TsnetStatus> => {
      if (opGen !== this.generation) {
        throw new TsnetError('Start superseded by a newer lifecycle operation', TsnetErrorCode.CANCELLED);
      }
      this.lastStateDir = dir;
      this.sessionActive = true;

      const connecting = cloneStatus(this.status);
      connecting.state = 'connecting';
      connecting.hostname = options.hostname.trim().length > 0 ? options.hostname.trim() : 'ohos-tsnet';
      connecting.lastError = '';
      this.applyParsed({ status: connecting, proxyPassword: '' });

      try {
        const raw = await this.bridge.start(cfg);
        const parsed = parseStatusEnvelopeWithSecrets(raw);
        if (opGen !== this.generation) {
          throw new TsnetError('Start superseded by a newer lifecycle operation', TsnetErrorCode.CANCELLED);
        }
        this.applyParsed(parsed);
        return this.currentStatus();
      } catch (e) {
        const err = this.normalizeError(e);
        if (opGen === this.generation && err.code !== TsnetErrorCode.CANCELLED) {
          this.sessionActive = false;
          const failed = createInitialStatus();
          failed.state = 'error';
          failed.hostname = connecting.hostname;
          failed.authUrl = this.status.authUrl;
          failed.lastError = err.message;
          this.applyParsed({ status: failed, proxyPassword: '' });
        }
        throw err;
      }
    });
  }

  async refreshStatus(): Promise<TsnetStatus> {
    const opGen = this.generation;
    return this.enqueue<TsnetStatus>(async (): Promise<TsnetStatus> => {
      const raw = await this.bridge.status();
      const parsed = parseStatusEnvelopeWithSecrets(raw);
      if (opGen === this.generation) {
        this.applyParsed(parsed);
      }
      return this.currentStatus();
    });
  }

  async notifyNetworkChange(): Promise<TsnetStatus> {
    if (!this.sessionActive || this.status.state === 'paused' || this.status.state === 'stopped') {
      return this.currentStatus();
    }
    const opGen = this.generation;
    return this.enqueue<TsnetStatus>(async (): Promise<TsnetStatus> => {
      if (opGen !== this.generation || !this.sessionActive || this.status.state === 'paused') {
        return this.currentStatus();
      }
      const raw = await this.bridge.notifyNetworkChange();
      const parsed = parseStatusEnvelopeWithSecrets(raw);
      if (opGen === this.generation) {
        this.applyParsed(parsed);
      }
      return this.currentStatus();
    });
  }

  /**
   * Sends a direct HTTP/HTTPS request through tsnet without touching global
   * connection.setAppHttpProxy or requiring 407 proxy auth callbacks.
   */
  async fetch(request: TsnetFetchRequest): Promise<TsnetFetchResponse> {
    const reqJson = buildFetchRequestJson(request);
    try {
      const raw = await this.bridge.fetch(reqJson);
      return parseFetchEnvelope(raw);
    } catch (e) {
      throw this.normalizeError(e as Object);
    }
  }

  /**
   * Opens a dedicated 127.0.0.1:<port> TCP tunnel forwarded straight to a tailnet
   * target (host:port). Enables HarmonyOS TCPSocket, SSH, DB drivers, gRPC, and
   * 3rd-party native SDKs with zero proxy handshake modifications.
   */
  async openForward(targetAddr: string): Promise<TsnetForwardHandle> {
    const trimmed = targetAddr.trim();
    if (trimmed.length === 0) {
      throw new TsnetError('targetAddr is required', TsnetErrorCode.INVALID_ARGUMENT);
    }
    try {
      const raw = await this.bridge.openForward(trimmed);
      const info = parseForwardEnvelope(raw);
      return {
        id: info.id,
        targetAddr: info.targetAddr,
        localAddr: info.localAddr,
        localHost: info.localHost,
        localPort: info.localPort,
        close: (): Promise<void> => this.closeForward(info.id),
      };
    } catch (e) {
      throw this.normalizeError(e as Object);
    }
  }

  async closeForward(forwardId: string): Promise<void> {
    const trimmed = forwardId.trim();
    if (trimmed.length === 0) {
      return;
    }
    try {
      const raw = await this.bridge.closeForward(trimmed);
      const parsed = parseStatusEnvelopeWithSecrets(raw);
      this.applyParsed(parsed);
    } catch (e) {
      throw this.normalizeError(e as Object);
    }
  }

  async pause(): Promise<TsnetStatus> {
    this.cancelScheduledPause();
    if (!this.sessionActive) {
      return this.currentStatus();
    }
    const opGen = ++this.generation;
    this.proxyPassword = '';
    this.clearAppProxySafe();

    return this.enqueue<TsnetStatus>(async (): Promise<TsnetStatus> => {
      if (opGen !== this.generation || !this.sessionActive) {
        return this.currentStatus();
      }
      const raw = await this.bridge.pause();
      const parsed = parseStatusEnvelopeWithSecrets(raw);
      this.applyParsed(parsed);
      return this.currentStatus();
    });
  }

  async resume(): Promise<TsnetStatus> {
    this.cancelScheduledPause();
    if (!this.sessionActive) {
      return this.currentStatus();
    }
    if (this.status.state === 'connected') {
      return this.notifyNetworkChange();
    }
    const opGen = ++this.generation;
    return this.enqueue<TsnetStatus>(async (): Promise<TsnetStatus> => {
      if (opGen !== this.generation || !this.sessionActive) {
        return this.currentStatus();
      }
      const raw = await this.bridge.resume();
      const parsed = parseStatusEnvelopeWithSecrets(raw);
      if (opGen === this.generation) {
        this.applyParsed(parsed);
      }
      return this.currentStatus();
    });
  }

  async clearState(stateDir?: string): Promise<TsnetStatus> {
    this.cancelScheduledPause();
    const targetDir = stateDir && stateDir.trim().length > 0 ? stateDir.trim() : this.lastStateDir;
    const opGen = ++this.generation;
    return this.enqueue<TsnetStatus>(async (): Promise<TsnetStatus> => {
      const raw = targetDir.length > 0
        ? await this.bridge.clearState(targetDir)
        : await this.bridge.clearState();
      const parsed = parseStatusEnvelopeWithSecrets(raw);
      if (opGen === this.generation) {
        if (parsed.status.state === 'stopped') {
          this.sessionActive = false;
        }
        this.applyParsed(parsed);
      }
      return this.currentStatus();
    });
  }

  async stop(): Promise<TsnetStatus> {
    this.cancelScheduledPause();
    this.generation++;
    this.sessionActive = false;
    this.proxyPassword = '';
    this.clearAppProxySafe();

    try {
      const raw = await this.bridge.stop();
      const parsed = parseStatusEnvelopeWithSecrets(raw);
      this.applyParsed(parsed);
      return this.currentStatus();
    } catch (e) {
      const err = this.normalizeError(e as Object);
      const stopped = createInitialStatus();
      stopped.lastError = err.message;
      this.applyParsed({ status: stopped, proxyPassword: '' });
      throw err;
    }
  }

  async dispose(): Promise<void> {
    this.detachEventHook();
    this.listeners.clear();
    this.eventListeners.clear();
    await this.stop().catch(() => {});
  }

  private attachEventHook(): void {
    if (this.eventHookAttached || !this.bridge.setEventCallback) {
      return;
    }
    this.eventHookAttached = true;
    try {
      this.bridge.setEventCallback((rawJson: string) => {
        this.handleNativeEvent(rawJson);
      });
    } catch {
      this.eventHookAttached = false;
    }
  }

  private detachEventHook(): void {
    if (!this.eventHookAttached || !this.bridge.setEventCallback) {
      return;
    }
    this.eventHookAttached = false;
    try {
      this.bridge.setEventCallback(null);
    } catch {
      // Ignore detach errors on shutdown.
    }
  }

  private handleNativeEvent(rawJson: string): void {
    const ev = parseEventJson(rawJson);
    if (!ev) {
      return;
    }
    let statusUpdated = false;
    const next = cloneStatus(this.status);
    if (ev.type === 'auth_url' && ev.authUrl.length > 0) {
      next.authUrl = ev.authUrl;
      statusUpdated = true;
    }
    if (ev.type === 'peers_updated') {
      next.peers = ev.peers;
      statusUpdated = true;
    }
    if (ev.type === 'health_changed') {
      next.health = ev.health;
      statusUpdated = true;
    }
    if (ev.status) {
      next.peers = ev.status.peers.length > 0 ? ev.status.peers : next.peers;
      next.health = ev.status.health;
      next.authUrl = ev.status.authUrl;
      next.tailnetIp = ev.status.tailnetIp.length > 0 ? ev.status.tailnetIp : next.tailnetIp;
      next.tailnetIps = ev.status.tailnetIps.length > 0 ? ev.status.tailnetIps : next.tailnetIps;
      next.magicDnsSuffix = ev.status.magicDnsSuffix.length > 0 ? ev.status.magicDnsSuffix : next.magicDnsSuffix;
      statusUpdated = true;
    }

    if (statusUpdated) {
      this.status = next;
      const snap = cloneStatus(next);
      this.notifyStatusListeners(snap);
    }

    this.eventListeners.forEach((fn: (event: TsnetEvent) => void) => {
      try {
        fn(ev);
      } catch {
        // Isolate subscriber exceptions.
      }
    });
  }

  private enqueue<T>(task: () => Promise<T>): Promise<T> {
    const run = this.opChain.then(task, task);
    this.opChain = run.then(
      () => {},
      () => {}
    );
    return run;
  }

  private clearAppProxySafe(): void {
    if (!this.proxyApplier) {
      return;
    }
    try {
      this.proxyApplier.clearProxy();
    } catch {
      // Proxy cleanup must never abort lifecycle transitions.
    }
  }

  private normalizeError(e: Object | null | undefined): TsnetError {
    if (e instanceof TsnetError) {
      return e;
    }
    return new TsnetError(formatTsnetError(e), TsnetErrorCode.NATIVE_FAILURE);
  }

  private applyParsed(parsed: ParsedStatusResult): void {
    this.status = parsed.status;
    if (parsed.status.state === 'connected' && parsed.proxyPassword.length > 0) {
      this.proxyPassword = parsed.proxyPassword;
    } else if (parsed.status.state !== 'connected') {
      this.proxyPassword = '';
    }

    if (this.proxyApplier) {
      const ep = this.currentHttpProxy();
      try {
        if (ep) {
          this.proxyApplier.applyProxy(ep);
        } else {
          this.proxyApplier.clearProxy();
        }
      } catch {
        // Isolate proxy applier failures from status propagation.
      }
    }
    this.notifyStatusListeners(cloneStatus(this.status));
  }

  private notifyStatusListeners(snapshot: TsnetStatus): void {
    this.listeners.forEach((fn: (s: TsnetStatus) => void) => {
      try {
        fn(snapshot);
      } catch {
        // Isolate misbehaving subscriber callbacks so other listeners still fire.
      }
    });
  }
}
