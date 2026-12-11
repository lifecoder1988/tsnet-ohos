import { describe, it, expect } from '@ohos/hypium';
import {
  buildStartConfigJson,
  formatTsnetError,
  parseHostPort,
  parseStatusEnvelope,
  ProxyEndpoint,
  TsnetError,
  TsnetErrorCode,
  TsnetNativeBridge,
  TsnetProxyApplier,
  TsnetStatus,
} from '../main/ets/TsnetTypes';
import { TsnetClient } from '../main/ets/TsnetClient';

class MockBridge implements TsnetNativeBridge {
  lastConfig: string = '';
  lastClearedDir: string = '';
  currentState: string = 'stopped';
  stoppedCount: number = 0;
  notifyCount: number = 0;
  resumeCount: number = 0;
  passSeq: number = 0;

  private envelope(): string {
    const connected = this.currentState === 'connected';
    const httpAddr = connected ? '127.0.0.1:42001' : '';
    const socksAddr = connected ? '127.0.0.1:42002' : '';
    const ip = connected ? '100.64.0.88' : '';
    const pass = 'secret-' + String(this.passSeq);
    const realm = 'tsnet-realm-' + String(this.passSeq);
    return '{"ok":true,"data":{"state":"' + this.currentState +
      '","hostname":"ohos-demo","tailnetIp":"' + ip +
      '","tailnetIps":' + (connected ? '["100.64.0.88"]' : '[]') +
      ',"magicDnsSuffix":"example.ts.net","httpProxyAddr":"' + httpAddr +
      '","socks5ProxyAddr":"' + socksAddr +
      '","proxyUsername":"tsnet","proxyPassword":"' + pass +
      '","proxyRealm":"' + realm + '","lastError":""}}';
  }

  async start(configJson: string): Promise<string> {
    this.lastConfig = configJson;
    this.passSeq += 1;
    this.currentState = 'connected';
    return this.envelope();
  }

  async status(): Promise<string> {
    return this.envelope();
  }

  async notifyNetworkChange(): Promise<string> {
    this.notifyCount += 1;
    return this.envelope();
  }

  async pause(): Promise<string> {
    this.currentState = 'paused';
    return this.envelope();
  }

  async resume(): Promise<string> {
    this.resumeCount += 1;
    this.passSeq += 1;
    this.currentState = 'connected';
    return this.envelope();
  }

  async clearState(stateDir?: string): Promise<string> {
    this.lastClearedDir = stateDir !== undefined ? stateDir : '';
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

interface FakeBusinessError {
  code: number;
  message: string;
}

export default function tsnetUnitTest(): void {
  describe('TsnetTypesAndParsers', () => {
    it('parses_ipv4_ipv6_host_port_and_rejects_invalid_values', 0, () => {
      const ok = parseHostPort('127.0.0.1:42001');
      expect(ok.host).assertEqual('127.0.0.1');
      expect(ok.port).assertEqual(42001);

      const v6 = parseHostPort('[::1]:42002');
      expect(v6.host).assertEqual('::1');
      expect(v6.port).assertEqual(42002);

      expect(parseHostPort('invalid').port).assertEqual(0);
      expect(parseHostPort('a:b:42001').port).assertEqual(0);
      expect(parseHostPort('127.0.0.1:70000').port).assertEqual(0);
      expect(parseHostPort('127.0.0.1:0').port).assertEqual(0);
      expect(parseHostPort('[::1]').port).assertEqual(0);
    });

    it('builds_start_config_validates_state_dir_and_parses_envelopes', 0, () => {
      let missingDirCaught = false;
      try {
        buildStartConfigJson({ stateDir: '   ', hostname: 'x' });
      } catch (e) {
        missingDirCaught = e instanceof TsnetError && e.code === TsnetErrorCode.INVALID_ARGUMENT;
      }
      expect(missingDirCaught).assertTrue();

      const cfg = buildStartConfigJson({
        stateDir: '/data/storage/el2/base/files/tsnet',
        hostname: 'my-ohos-device',
        authKey: 'tskey-auth-demo',
        controlUrl: 'https://headscale.example.com',
        ephemeral: true,
        routeMode: 'tailnet_only',
        routeSuffixes: ['.internal.example'],
        routeCidrs: ['10.20.0.0/16'],
      });
      expect(cfg.includes('my-ohos-device')).assertTrue();
      expect(cfg.includes('headscale.example.com')).assertTrue();
      expect(cfg.includes('10.20.0.0/16')).assertTrue();

      const status = parseStatusEnvelope(
        '{"ok":true,"data":{"state":"connected","hostname":"my-ohos-device","tailnetIp":"100.64.0.7","tailnetIps":["100.64.0.7"],"magicDnsSuffix":"demo.ts.net","httpProxyAddr":"127.0.0.1:41001","socks5ProxyAddr":"127.0.0.1:41002","proxyUsername":"tsnet","proxyPassword":"pw","proxyRealm":"tsnet-abc123"}}'
      );
      expect(status.running).assertTrue();
      expect(status.state).assertEqual('connected');
      expect(status.httpProxyPort).assertEqual(41001);
      expect(status.socks5ProxyPort).assertEqual(41002);
      expect(status.proxyRealm).assertEqual('tsnet-abc123');
      expect(status.tailnetIp).assertEqual('100.64.0.7');

      let caught = false;
      try {
        parseStatusEnvelope('{"ok":false,"code":"TIMEOUT","error":"control unreachable"}');
      } catch (e) {
        caught =
          e instanceof TsnetError &&
          e.code === TsnetErrorCode.TIMEOUT &&
          e.message === 'control unreachable';
      }
      expect(caught).assertTrue();

      const bizErr: FakeBusinessError = { code: 2300007, message: 'Couldn\'t connect to server' };
      expect(formatTsnetError(bizErr)).assertEqual('[2300007] Couldn\'t connect to server');
    });
  });

  describe('TsnetClientLifecycle', () => {
    it('starts_pauses_resumes_with_rotated_realm_and_stops', 0, async () => {
      const bridge = new MockBridge();
      const applier = new MockProxyApplier();
      const client = new TsnetClient(bridge, applier);

      const states: string[] = [];
      // Register a misbehaving listener to verify callback isolation.
      const unsubBad = client.subscribe(() => {
        throw new Error('listener boom');
      });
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
      const firstRealm = applier.applied?.realm ?? '';
      expect(firstRealm.length > 0).assertTrue();
      expect(client.currentSocks5Proxy()?.port).assertEqual(42002);

      // Pause clears proxy and transitions to paused (running === false),
      // yet resume() must still succeed without deadlocking.
      const paused = await client.pause();
      expect(paused.state).assertEqual('paused');
      expect(paused.running).assertFalse();
      expect(applier.applied).assertNull();
      expect(client.currentHttpProxy()).assertNull();
      expect(client.currentSocks5Proxy()).assertNull();

      const resumed = await client.resume();
      expect(resumed.state).assertEqual('connected');
      expect(bridge.resumeCount).assertEqual(1);
      expect(applier.applied !== null).assertTrue();
      expect(applier.applied?.realm !== firstRealm).assertTrue();

      // Resume while already connected delegates to notifyNetworkChange instead of cold restart.
      await client.resume();
      expect(bridge.notifyCount).assertEqual(1);
      expect(bridge.resumeCount).assertEqual(1);

      const stopped = await client.stop();
      unsubBad();
      unsub();
      expect(stopped.state).assertEqual('stopped');
      expect(stopped.running).assertFalse();
      expect(applier.applied).assertNull();
      expect(applier.clearCount > 0).assertTrue();
      expect(bridge.stoppedCount).assertEqual(1);
      expect(states.includes('connecting')).assertTrue();
      expect(states.includes('paused')).assertTrue();
      expect(states[states.length - 1]).assertEqual('stopped');

      // ClearState works even after stop() by passing the stateDir.
      await client.clearState('/tmp/tsnet-state');
      expect(bridge.lastClearedDir).assertEqual('/tmp/tsnet-state');
    });
  });
}
