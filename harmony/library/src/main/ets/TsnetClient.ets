import {
  buildStartConfigJson,
  cloneStatus,
  createInitialStatus,
  formatTsnetError,
  parseStatusEnvelope,
  ProxyEndpoint,
  TsnetError,
  TsnetErrorCode,
  TsnetNativeBridge,
  TsnetProxyApplier,
  TsnetStartOptions,
  TsnetStatus,
} from './TsnetTypes';

export class TsnetClient {
  private readonly bridge: TsnetNativeBridge;
  private readonly proxyApplier: TsnetProxyApplier | null;
  private readonly listeners: Set<(status: TsnetStatus) => void> = new Set();

  private status: TsnetStatus = createInitialStatus();
  private sessionActive: boolean = false;
  private lastStateDir: string = '';
  private opChain: Promise<void> = Promise.resolve();
  private generation: number = 0;
  private pauseTimer: number = -1;

  constructor(bridge: TsnetNativeBridge, proxyApplier: TsnetProxyApplier | null = null) {
    this.bridge = bridge;
    this.proxyApplier = proxyApplier;
  }

  currentStatus(): TsnetStatus {
    return cloneStatus(this.status);
  }

  currentHttpProxy(): ProxyEndpoint | null {
    if (
      this.status.state !== 'connected' ||
      this.status.httpProxyHost.length === 0 ||
      this.status.httpProxyPort <= 0
    ) {
      return null;
    }
    return {
      host: this.status.httpProxyHost,
      port: this.status.httpProxyPort,
      username: this.status.proxyUsername,
      password: this.status.proxyPassword,
      realm: this.status.proxyRealm,
    };
  }

  currentSocks5Proxy(): ProxyEndpoint | null {
    if (
      this.status.state !== 'connected' ||
      this.status.socks5ProxyHost.length === 0 ||
      this.status.socks5ProxyPort <= 0
    ) {
      return null;
    }
    return {
      host: this.status.socks5ProxyHost,
      port: this.status.socks5ProxyPort,
      username: this.status.proxyUsername,
      password: this.status.proxyPassword,
      realm: this.status.proxyRealm,
    };
  }

  subscribe(listener: (status: TsnetStatus) => void): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  /**
   * Schedules a delayed pause after entering background so short app switches
   * (e.g. copying an auth key or completing OAuth in a browser) do not tear
   * down live tunnels immediately. Call cancelScheduledPause() in onForeground().
   */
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
      this.applyStatus(connecting);

      try {
        const raw = await this.bridge.start(cfg);
        const next = parseStatusEnvelope(raw);
        if (opGen !== this.generation) {
          throw new TsnetError('Start superseded by a newer lifecycle operation', TsnetErrorCode.CANCELLED);
        }
        this.applyStatus(next);
        return this.currentStatus();
      } catch (e) {
        const err = this.normalizeError(e);
        if (opGen === this.generation && err.code !== TsnetErrorCode.CANCELLED) {
          this.sessionActive = false;
          const failed = createInitialStatus();
          failed.state = 'error';
          failed.hostname = connecting.hostname;
          failed.lastError = err.message;
          this.applyStatus(failed);
        }
        throw err;
      }
    });
  }

  async refreshStatus(): Promise<TsnetStatus> {
    const opGen = this.generation;
    return this.enqueue<TsnetStatus>(async (): Promise<TsnetStatus> => {
      const raw = await this.bridge.status();
      const next = parseStatusEnvelope(raw);
      if (opGen === this.generation) {
        this.applyStatus(next);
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
      const next = parseStatusEnvelope(raw);
      if (opGen === this.generation) {
        this.applyStatus(next);
      }
      return this.currentStatus();
    });
  }

  async pause(): Promise<TsnetStatus> {
    this.cancelScheduledPause();
    if (!this.sessionActive) {
      return this.currentStatus();
    }
    const opGen = ++this.generation;
    // Clear system app HTTP proxy immediately before native pause finishes to
    // prevent background requests hitting a torn-down or squatted loopback port.
    this.clearAppProxySafe();

    return this.enqueue<TsnetStatus>(async (): Promise<TsnetStatus> => {
      if (opGen !== this.generation || !this.sessionActive) {
        return this.currentStatus();
      }
      const raw = await this.bridge.pause();
      const next = parseStatusEnvelope(raw);
      this.applyStatus(next);
      return this.currentStatus();
    });
  }

  async resume(): Promise<TsnetStatus> {
    this.cancelScheduledPause();
    if (!this.sessionActive) {
      return this.currentStatus();
    }
    // If still connected (returned from background within grace period), just
    // trigger a lightweight network change check instead of tearing down tunnels.
    if (this.status.state === 'connected') {
      return this.notifyNetworkChange();
    }
    const opGen = ++this.generation;
    return this.enqueue<TsnetStatus>(async (): Promise<TsnetStatus> => {
      if (opGen !== this.generation || !this.sessionActive) {
        return this.currentStatus();
      }
      const raw = await this.bridge.resume();
      const next = parseStatusEnvelope(raw);
      if (opGen === this.generation) {
        this.applyStatus(next);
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
      const next = parseStatusEnvelope(raw);
      if (opGen === this.generation) {
        if (next.state === 'stopped') {
          this.sessionActive = false;
        }
        this.applyStatus(next);
      }
      return this.currentStatus();
    });
  }

  async stop(): Promise<TsnetStatus> {
    this.cancelScheduledPause();
    this.generation++;
    this.sessionActive = false;
    this.clearAppProxySafe();

    // Call bridge.stop() immediately (not blocked behind a 45s in-flight start)
    // so Go's controller cancels any in-flight tsnet.Up() promptly.
    try {
      const raw = await this.bridge.stop();
      const next = parseStatusEnvelope(raw);
      this.applyStatus(next);
      return this.currentStatus();
    } catch (e) {
      const err = this.normalizeError(e);
      const stopped = createInitialStatus();
      stopped.lastError = err.message;
      this.applyStatus(stopped);
      throw err;
    }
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

  private applyStatus(next: TsnetStatus): void {
    this.status = next;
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
    const snapshot = cloneStatus(next);
    this.listeners.forEach((fn: (s: TsnetStatus) => void) => {
      try {
        fn(snapshot);
      } catch {
        // Isolate misbehaving subscriber callbacks so other listeners still fire.
      }
    });
  }
}
