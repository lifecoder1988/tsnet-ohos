import {
  buildStartConfigJson,
  cloneStatus,
  createInitialStatus,
  parseStatusEnvelope,
  ProxyEndpoint,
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

  constructor(bridge: TsnetNativeBridge, proxyApplier: TsnetProxyApplier | null = null) {
    this.bridge = bridge;
    this.proxyApplier = proxyApplier;
  }

  currentStatus(): TsnetStatus {
    return cloneStatus(this.status);
  }

  currentHttpProxy(): ProxyEndpoint | null {
    if (!this.status.running || this.status.httpProxyHost.length === 0 || this.status.httpProxyPort <= 0) {
      return null;
    }
    return {
      host: this.status.httpProxyHost,
      port: this.status.httpProxyPort,
      username: this.status.proxyUsername,
      password: this.status.proxyPassword,
    };
  }

  currentSocks5Proxy(): ProxyEndpoint | null {
    if (this.status.socks5ProxyHost.length === 0 || this.status.socks5ProxyPort <= 0) {
      return null;
    }
    return {
      host: this.status.socks5ProxyHost,
      port: this.status.socks5ProxyPort,
      username: this.status.proxyUsername,
      password: this.status.proxyPassword,
    };
  }

  subscribe(listener: (status: TsnetStatus) => void): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  async start(options: TsnetStartOptions): Promise<TsnetStatus> {
    const cfg = buildStartConfigJson(options);
    const raw = await this.bridge.start(cfg);
    const next = parseStatusEnvelope(raw);
    this.applyStatus(next);
    return this.currentStatus();
  }

  async refreshStatus(): Promise<TsnetStatus> {
    const raw = await this.bridge.status();
    const next = parseStatusEnvelope(raw);
    this.applyStatus(next);
    return this.currentStatus();
  }

  async notifyNetworkChange(): Promise<TsnetStatus> {
    if (!this.status.running) {
      return this.currentStatus();
    }
    const raw = await this.bridge.notifyNetworkChange();
    const next = parseStatusEnvelope(raw);
    this.applyStatus(next);
    return this.currentStatus();
  }

  async pause(): Promise<TsnetStatus> {
    if (!this.status.running) {
      return this.currentStatus();
    }
    const raw = await this.bridge.pause();
    const next = parseStatusEnvelope(raw);
    this.applyStatus(next);
    return this.currentStatus();
  }

  async resume(): Promise<TsnetStatus> {
    if (!this.status.running) {
      return this.currentStatus();
    }
    const raw = await this.bridge.resume();
    const next = parseStatusEnvelope(raw);
    this.applyStatus(next);
    return this.currentStatus();
  }

  async clearState(): Promise<TsnetStatus> {
    const raw = await this.bridge.clearState();
    const next = parseStatusEnvelope(raw);
    this.applyStatus(next);
    return this.currentStatus();
  }

  async stop(): Promise<TsnetStatus> {
    if (this.proxyApplier) {
      this.proxyApplier.clearProxy();
    }
    const raw = await this.bridge.stop();
    const next = parseStatusEnvelope(raw);
    this.applyStatus(next);
    return this.currentStatus();
  }

  private applyStatus(next: TsnetStatus): void {
    this.status = next;
    if (this.proxyApplier) {
      const ep = this.currentHttpProxy();
      if (ep) {
        this.proxyApplier.applyProxy(ep);
      } else {
        this.proxyApplier.clearProxy();
      }
    }
    const snapshot = cloneStatus(next);
    this.listeners.forEach((fn: (s: TsnetStatus) => void) => {
      fn(snapshot);
    });
  }
}
