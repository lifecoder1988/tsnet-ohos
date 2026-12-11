import { BusinessError } from '@kit.BasicServicesKit';
import { connection, http } from '@kit.NetworkKit';
import { hilog } from '@kit.PerformanceAnalysisKit';
import { ProxyEndpoint, TsnetProxyApplier } from './TsnetTypes';

const LOG_DOMAIN: number = 0x7500;
const LOG_TAG: string = 'TsnetOhos';
const NETWORK_CHANGE_DEBOUNCE_MS: number = 400;
const DEFAULT_EXCLUSION_LIST: string[] = ['localhost', '127.0.0.1', '::1'];

export interface HarmonyAppProxyOptions {
  extraExclusions?: string[];
  failClosed?: boolean;
}

export class HarmonyAppProxy implements TsnetProxyApplier {
  private activeEndpoint: ProxyEndpoint | null = null;
  private proxyApplied: boolean = false;
  private netCon: connection.NetConnection | null = null;
  private debounceTimer: number = -1;
  private readonly exclusionList: string[];
  private readonly failClosed: boolean;

  constructor(options?: HarmonyAppProxyOptions) {
    const merged: string[] = [];
    for (let i = 0; i < DEFAULT_EXCLUSION_LIST.length; i++) {
      merged.push(DEFAULT_EXCLUSION_LIST[i]);
    }
    if (options && options.extraExclusions) {
      for (let i = 0; i < options.extraExclusions.length; i++) {
        const entry = options.extraExclusions[i].trim();
        if (entry.length > 0 && merged.indexOf(entry) < 0) {
          merged.push(entry);
        }
      }
    }
    this.exclusionList = merged;
    this.failClosed = options !== undefined && options.failClosed === true;
  }

  isProxyApplied(): boolean {
    return this.proxyApplied && this.activeEndpoint !== null;
  }

  applyProxy(endpoint: ProxyEndpoint): void {
    if (
      this.proxyApplied &&
      this.activeEndpoint !== null &&
      this.activeEndpoint.host === endpoint.host &&
      this.activeEndpoint.port === endpoint.port &&
      this.activeEndpoint.username === endpoint.username &&
      this.activeEndpoint.password === endpoint.password &&
      this.activeEndpoint.realm === endpoint.realm
    ) {
      return;
    }

    this.activeEndpoint = endpoint;
    const proxy: connection.HttpProxy = {
      host: endpoint.host,
      port: endpoint.port,
      username: endpoint.username,
      password: endpoint.password,
      exclusionList: this.copyExclusions(),
    };
    try {
      connection.setAppHttpProxy(proxy);
      this.proxyApplied = true;
      hilog.info(LOG_DOMAIN, LOG_TAG, 'Applied app HTTP proxy %{private}s:%{private}d', endpoint.host, endpoint.port);
    } catch (e) {
      this.proxyApplied = false;
      const err = e as BusinessError;
      hilog.warn(LOG_DOMAIN, LOG_TAG, 'connection.setAppHttpProxy failed code=%{public}d', err && err.code ? err.code : -1);
      if (this.failClosed) {
        throw e as Error;
      }
    }
  }

  clearProxy(): void {
    this.activeEndpoint = null;
    this.proxyApplied = false;
    try {
      const emptyProxy: connection.HttpProxy = {
        host: '',
        port: 0,
        exclusionList: [],
      };
      connection.setAppHttpProxy(emptyProxy);
    } catch (e) {
      const err = e as BusinessError;
      hilog.debug(LOG_DOMAIN, LOG_TAG, 'clearProxy ignored error code=%{public}d', err && err.code ? err.code : -1);
    }
  }

  currentEndpoint(): ProxyEndpoint | null {
    if (!this.activeEndpoint || this.activeEndpoint.port <= 0) {
      return null;
    }
    return this.activeEndpoint;
  }

  toHttpProxy(): http.HttpProxy | null {
    const ep = this.currentEndpoint();
    if (!ep) {
      return null;
    }
    return {
      host: ep.host,
      port: ep.port,
      username: ep.username,
      password: ep.password,
      exclusionList: this.copyExclusions(),
    };
  }

  /**
   * Safely answers ArkWeb's onHttpAuthRequest callback ONLY when BOTH host AND
   * per-launch random realm match the active local proxy endpoint. This defends
   * against malicious web pages sending HTTP 401 with a forged realm or local
   * port spoofing to steal loopback proxy credentials.
   */
  handleArkWebHttpAuth(
    host: string,
    realm: string,
    confirm: (username: string, password: string) => boolean
  ): boolean {
    const ep = this.currentEndpoint();
    if (!ep || ep.realm.length === 0) {
      return false;
    }
    if (host === ep.host && realm === ep.realm) {
      return confirm(ep.username, ep.password);
    }
    return false;
  }

  /**
   * Helper for ArkWeb onLoadIntercept: returns true if the URL targets loopback
   * hosts (127.0.0.1 / localhost / [::1]) and should be blocked from web content.
   */
  isBlockedLoopbackUrl(rawUrl: string): boolean {
    const lower = rawUrl.trim().toLowerCase();
    return (
      /^https?:\/\/(127\.\d+\.\d+\.\d+|localhost|\[::1\]|0\.0\.0\.0)(:|\/|$)/.test(lower) ||
      /^wss?:\/\/(127\.\d+\.\d+\.\d+|localhost|\[::1\]|0\.0\.0\.0)(:|\/|$)/.test(lower)
    );
  }

  startNetworkObserver(onChange: () => void): void {
    if (this.netCon) {
      return;
    }
    try {
      const netCon = connection.createNetConnection();
      const schedule = (): void => {
        if (this.debounceTimer >= 0) {
          clearTimeout(this.debounceTimer);
        }
        this.debounceTimer = setTimeout(() => {
          this.debounceTimer = -1;
          onChange();
        }, NETWORK_CHANGE_DEBOUNCE_MS);
      };
      netCon.on('netAvailable', () => schedule());
      netCon.on('netCapabilitiesChange', () => schedule());
      netCon.on('netConnectionPropertiesChange', () => schedule());
      netCon.on('netLost', () => schedule());
      netCon.on('netUnavailable', () => schedule());
      this.netCon = netCon;
      netCon.register((err: BusinessError) => {
        if (err && err.code) {
          hilog.warn(LOG_DOMAIN, LOG_TAG, 'NetConnection register failed code=%{public}d', err.code);
          if (this.netCon === netCon) {
            this.netCon = null;
          }
        }
      });
    } catch (e) {
      const err = e as BusinessError;
      hilog.warn(LOG_DOMAIN, LOG_TAG, 'Network change observer unavailable code=%{public}d', err && err.code ? err.code : -1);
    }
  }

  stopNetworkObserver(): void {
    if (this.debounceTimer >= 0) {
      clearTimeout(this.debounceTimer);
      this.debounceTimer = -1;
    }
    if (this.netCon) {
      const netCon = this.netCon;
      this.netCon = null;
      try {
        netCon.unregister((err: BusinessError) => {
          if (err && err.code) {
            hilog.debug(LOG_DOMAIN, LOG_TAG, 'NetConnection unregister code=%{public}d', err.code);
          }
        });
      } catch (e) {
        const err = e as BusinessError;
        hilog.debug(LOG_DOMAIN, LOG_TAG, 'stopNetworkObserver cleanup code=%{public}d', err && err.code ? err.code : -1);
      }
    }
  }

  private copyExclusions(): string[] {
    const out: string[] = [];
    for (let i = 0; i < this.exclusionList.length; i++) {
      out.push(this.exclusionList[i]);
    }
    return out;
  }
}
