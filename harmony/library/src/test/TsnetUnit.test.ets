import { describe, it, expect } from '@ohos/hypium';
import {
  buildStartConfigJson,
  parseHostPort,
  parseStatusEnvelope,
  ProxyEndpoint,
  TsnetClient,
  TsnetError,
  TsnetNativeBridge,
  TsnetProxyApplier,
  TsnetStatus,
} from '../main/ets/TestExports';

class MockBridge implements TsnetNativeBridge {
  lastConfig: string = '';
  currentState: string = 'stopped';
  stoppedCount: number = 0;

  private envelope(): string {
    const running = this.currentState === 'connected';
    const httpAddr = running ? '127.0.0.1:42001' : '';
    const socksAddr = running ? '127.0.0.1:42002' : '';
    const ip = running ? '100.64.0.88' : '';
    return '{"ok":true,"data":{"state":"' + this.currentState +
      '","hostname":"ohos-demo","tailnetIp":"' + ip +
      '","tailnetIps":' + (running ? '["100.64.0.88"]' : '[]') +
      ',"magicDnsSuffix":"example.ts.net","httpProxyAddr":"' + httpAddr +
      '","socks5ProxyAddr":"' + socksAddr +
      '","proxyUsername":"tsnet","proxyPassword":"secret-password","lastError":""}}';
  }

  async start(configJson: string): Promise<string> {
    this.lastConfig = configJson;
    this.currentState = 'connected';
    return this.envelope();
  }

  async status(): Promise<string> {
    return this.envelope();
  }

  async notifyNetworkChange(): Promise<string> {
    return this.envelope();
  }

  async pause(): Promise<string> {
    this.currentState = 'stopped';
    return this.envelope();
  }

  async resume(): Promise<string> {
    this.currentState = 'connected';
    return this.envelope();
  }

  async clearState(): Promise<string> {
    this.currentState = 'stopped';
    return this.envelope();
  }

  async stop(): Promise<string> {
    this.stoppedCount += 1;
    this.currentState = 'stopped';
    return this.envelope();
  }
}

class MockProxyApplier implements TsnetProxyApplier {
  applied: ProxyEndpoint | null = null;
  clearCount: number = 0;

  applyProxy(endpoint: ProxyEndpoint): void {
    this.applied = endpoint;
  }

  clearProxy(): void {
    this.applied = null;
    this.clearCount += 1;
  }
}

export default function tsnetUnitTest(): void {
  describe('TsnetTypesAndParsers', () => {
    it('parses_host_port_and_rejects_invalid_values', 0, () => {
      const ok = parseHostPort('127.0.0.1:42001');
      expect(ok.host).assertEqual('127.0.0.1');
      expect(ok.port).assertEqual(42001);
      expect(parseHostPort('invalid').port).assertEqual(0);
      expect(parseHostPort('127.0.0.1:70000').port).assertEqual(0);
      expect(parseHostPort('127.0.0.1:0').port).assertEqual(0);
    });

    it('builds_start_config_and_parses_status_envelopes', 0, () => {
      const cfg = buildStartConfigJson({
        stateDir: '/data/storage/el2/base/files/tsnet',
        hostname: 'my-ohos-device',
        authKey: 'tskey-auth-demo',
        controlUrl: 'https://headscale.example.com',
        ephemeral: true,
        routeMode: 'tailnet_only',
        routeSuffixes: ['.internal.example'],
      });
      expect(cfg.includes('my-ohos-device')).assertTrue();
      expect(cfg.includes('headscale.example.com')).assertTrue();
      expect(cfg.includes('.internal.example')).assertTrue();

      const status = parseStatusEnvelope(
        '{"ok":true,"data":{"state":"connected","hostname":"my-ohos-device","tailnetIp":"100.64.0.7","tailnetIps":["100.64.0.7"],"magicDnsSuffix":"demo.ts.net","httpProxyAddr":"127.0.0.1:41001","socks5ProxyAddr":"127.0.0.1:41002","proxyUsername":"tsnet","proxyPassword":"pw"}}'
      );
      expect(status.running).assertTrue();
      expect(status.state).assertEqual('connected');
      expect(status.httpProxyPort).assertEqual(41001);
      expect(status.socks5ProxyPort).assertEqual(41002);
      expect(status.tailnetIp).assertEqual('100.64.0.7');

      let caught = false;
      try {
        parseStatusEnvelope('{"ok":false,"error":"control unreachable"}');
      } catch (e) {
        caught = e instanceof TsnetError && e.message === 'control unreachable';
      }
      expect(caught).assertTrue();
    });
  });

  describe('TsnetClientLifecycle', () => {
    it('starts_applies_proxy_notifies_listeners_and_stops', 0, async () => {
      const bridge = new MockBridge();
      const applier = new MockProxyApplier();
      const client = new TsnetClient(bridge, applier);

      const states: string[] = [];
      const unsub = client.subscribe((s: TsnetStatus) => {
        states.push(s.state);
      });

      const started = await client.start({
        stateDir: '/tmp/tsnet-state',
        hostname: 'ohos-demo',
        authKey: 'tskey-auth-test',
      });
      expect(started.state).assertEqual('connected');
      expect(started.running).assertTrue();
      expect(applier.applied !== null).assertTrue();
      expect(applier.applied?.port).assertEqual(42001);
      expect(client.currentSocks5Proxy()?.port).assertEqual(42002);

      const stopped = await client.stop();
      unsub();
      expect(stopped.state).assertEqual('stopped');
      expect(stopped.running).assertFalse();
      expect(applier.applied).assertNull();
      expect(applier.clearCount > 0).assertTrue();
      expect(bridge.stoppedCount).assertEqual(1);
      expect(states.length).assertEqual(2);
    });
  });
}
