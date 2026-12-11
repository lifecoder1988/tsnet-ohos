import { connection, http } from '@kit.NetworkKit';
import { hilog } from '@kit.PerformanceAnalysisKit';
import { ProxyEndpoint, TsnetProxyApplier } from './TsnetTypes';

const LOG_DOMAIN: number = 0x7500;
const LOG_TAG: string = 'TsnetOhos';
const NETWORK_CHANGE_DEBOUNCE_MS: number = 400;

export class HarmonyAppProxy implements TsnetProxyApplier {
  private activeEndpoint: ProxyEndpoint | null = null;
  private netCon: connection.NetConnection | null = null;
  private debounceTimer: number = -1;

  applyProxy(endpoint: ProxyEndpoint): void {
    this.activeEndpoint = endpoint;
    const proxy: connection.HttpProxy = {
      host: endpoint.host,
      port: endpoint.port,
      username: endpoint.username,
      password: endpoint.password,
      exclusionList: ['localhost', '127.0.0.1'],
    };
    try {
      connection.setAppHttpProxy(proxy);
      hilog.info(LOG_DOMAIN, LOG_TAG, 'Applied app HTTP proxy 127.0.0.1:%{public}d', endpoint.port);
    } catch {
      hilog.warn(LOG_DOMAIN, LOG_TAG, 'connection.setAppHttpProxy failed on current runtime');
    }
  }

  clearProxy(): void {
    this.activeEndpoint = null;
    try {
      const emptyProxy: connection.HttpProxy = {
        host: '',
        port: 0,
        exclusionList: [],
      };
      connection.setAppHttpProxy(emptyProxy);
    } catch {
      // Ignore cleanup errors on shutdown.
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
      exclusionList: ['localhost', '127.0.0.1'],
    };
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
      netCon.on('netLost', () => schedule());
      netCon.register((err) => {
        if (err && err.code) {
          hilog.debug(LOG_DOMAIN, LOG_TAG, 'NetConnection register failed code=%{public}d', err.code);
        }
      });
      this.netCon = netCon;
    } catch {
      hilog.debug(LOG_DOMAIN, LOG_TAG, 'Network change observer unavailable');
    }
  }

  stopNetworkObserver(): void {
    if (this.debounceTimer >= 0) {
      clearTimeout(this.debounceTimer);
      this.debounceTimer = -1;
    }
    if (this.netCon) {
      try {
        this.netCon.unregister(() => {});
      } catch {
        // Ignore cleanup errors.
      }
      this.netCon = null;
    }
  }
}
