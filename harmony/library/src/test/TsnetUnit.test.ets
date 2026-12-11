import { describe, it, expect } from '@ohos/hypium';
import {
  buildFetchRequestJson,
  buildStartConfigJson,
  formatTsnetError,
  parseEventJson,
  parseHostPort,
  parseStatusEnvelope,
  ProxyEndpoint,
  TsnetError,
  TsnetErrorCode,
  TsnetEvent,
  TsnetNativeBridge,
  TsnetProxyApplier,
  TsnetStatus,
} from '../main/ets/TsnetTypes';
import { TsnetClient } from '../main/ets/TsnetClient';

class MockBridge implements TsnetNativeBridge {
  lastConfig: string = '';
  lastClearedDir: string = '';
  lastFetchJson: string = '';
  lastOpenedForwardTarget: string = '';
  lastClosedForwardId: string = '';
  currentState: string = 'stopped';
  stoppedCount: number = 0;
  notifyCount: number = 0;
  resumeCount: number = 0;
  passSeq: number = 0;
  eventCb: ((eventJson: string) => void) | null = null;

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

  async fetch(requestJson: string): Promise<string> {
    this.lastFetchJson = requestJson;
    return '{"ok":true,"data":{"statusCode":200,"status":"200 OK","finalUrl":"https://api.example.ts.net/ping","headers":{"Content-Type":"text/plain"},"bodyBase64":"cG9uZw==","bodyText":"pong","truncated":false}}';
  }

  async openForward(targetAddr: string): Promise<string> {
    this.lastOpenedForwardTarget = targetAddr;
    return '{"ok":true,"data":{"id":"fwd-demo01","targetAddr":"' + targetAddr + '","localAddr":"127.0.0.1:43001","localHost":"127.0.0.1","localPort":43001}}';
  }

  async closeForward(forwardId: string): Promise<string> {
    this.lastClosedForwardId = forwardId;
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

  setEventCallback(callback: ((eventJson: string) => void) | null): void {
    this.eventCb = callback;
  }

  emitMockEvent(rawJson: string): void {
    if (this.eventCb) {
      this.eventCb(rawJson);
    }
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

    it('builds_configs_hides_proxy_password_from_status_and_parses_events', 0, () => {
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
        exitNode: '100.64.0.1',
        exitNodeAllowLanAccess: true,
        stateEncryptionKeyBase64: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=',
        ephemeral: true,
        routeMode: 'tailnet_only',
        routeSuffixes: ['.internal.example'],
        routeCidrs: ['10.20.0.0/16'],
      });
      expect(cfg.includes('my-ohos-device')).assertTrue();
      expect(cfg.includes('10.20.0.0/16')).assertTrue();
      expect(cfg.includes('exitNode')).assertTrue();
      expect(cfg.includes('stateEncryptionKeyBase64')).assertTrue();

      const fetchCfg = buildFetchRequestJson({ url: 'https://api.ts.net/v1', method: 'post', bodyText: 'hi' });
      expect(fetchCfg.includes('"method":"POST"')).assertTrue();

      const status = parseStatusEnvelope(
        '{"ok":true,"data":{"state":"connected","hostname":"my-ohos-device","tailnetIp":"100.64.0.7","tailnetIps":["100.64.0.7"],"magicDnsSuffix":"demo.ts.net","httpProxyAddr":"127.0.0.1:41001","socks5ProxyAddr":"127.0.0.1:41002","proxyUsername":"tsnet","proxyPassword":"super-secret-pw","proxyRealm":"tsnet-abc123"}}'
      );
      expect(status.running).assertTrue();
      expect(status.state).assertEqual('connected');
      expect(status.httpProxyPort).assertEqual(41001);
      expect(status.socks5ProxyPort).assertEqual(41002);
      expect(status.proxyRealm).assertEqual('tsnet-abc123');
      // Public TsnetStatus JSON serialization must NEVER contain proxyPassword.
      expect(JSON.stringify(status).includes('super-secret-pw')).assertFalse();

      const ev = parseEventJson('{"type":"auth_url","timestampMs":12345,"authUrl":"https://login.tailscale.com/a/xyz"}');
      expect(ev !== null).assertTrue();
      expect(ev?.type).assertEqual('auth_url');
      expect(ev?.authUrl).assertEqual('https://login.tailscale.com/a/xyz');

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

  describe('TsnetClientLifecycleAndDataPlane', () => {
    it('supports_lifecycle_push_events_direct_fetch_and_port_forwards', 0, async () => {
      const bridge = new MockBridge();
      const applier = new MockProxyApplier();
      const client = new TsnetClient(bridge, applier);

      const states: string[] = [];
      const events: TsnetEvent[] = [];
      const unsubBad = client.subscribe(() => {
        throw new Error('listener boom');
      });
      const unsub = client.subscribe((s: TsnetStatus) => {
        states.push(s.state);
      });
      const unsubEv = client.onEvent((ev: TsnetEvent) => {
        events.push(ev);
      });

      const started = await client.start({
        stateDir: '/tmp/tsnet-state',
        hostname: 'ohos-demo',
        authKey: 'tskey-auth-test',
      });
      expect(started.state).assertEqual('connected');
      expect(started.running).assertTrue();
      // ProxyApplier receives private password, while broadcasted TsnetStatus never contains it.
      expect(applier.applied !== null).assertTrue();
      expect(applier.applied?.password).assertEqual('secret-1');
      expect(JSON.stringify(started).includes('secret-1')).assertFalse();

      // Verify push event stream updates authUrl and peers in real time.
      bridge.emitMockEvent('{"type":"peers_updated","timestampMs":100,"peers":[{"id":"p1","hostname":"nas","dnsName":"nas.example.ts.net","tailnetIps":["100.64.0.9"],"online":true,"direct":true,"relay":"hkg","exitNode":false}]}');
      expect(events.length).assertEqual(1);
      expect(client.currentStatus().peers.length).assertEqual(1);
      expect(client.currentStatus().peers[0].direct).assertTrue();

      // Verify direct tsnet.fetch without proxy boilerplate.
      const fResp = await client.fetch({ url: 'https://api.example.ts.net/ping' });
      expect(fResp.statusCode).assertEqual(200);
      expect(fResp.bodyText).assertEqual('pong');

      // Verify openForward + handle.close().
      const fwd = await client.openForward('db.example.ts.net:5432');
      expect(fwd.id).assertEqual('fwd-demo01');
      expect(fwd.localPort).assertEqual(43001);
      expect(bridge.lastOpenedForwardTarget).assertEqual('db.example.ts.net:5432');
      await fwd.close();
      expect(bridge.lastClosedForwardId).assertEqual('fwd-demo01');

      // Pause clears proxy & private password; resume rotates both.
      const firstRealm = applier.applied?.realm ?? '';
      const paused = await client.pause();
      expect(paused.state).assertEqual('paused');
      expect(applier.applied).assertNull();

      const resumed = await client.resume();
      expect(resumed.state).assertEqual('connected');
      expect(applier.applied?.realm !== firstRealm).assertTrue();
      expect(applier.applied?.password).assertEqual('secret-2');

      // Resume while already connected triggers lightweight notifyNetworkChange.
      await client.resume();
      expect(bridge.notifyCount).assertEqual(1);

      await client.dispose();
      unsubBad();
      unsub();
      unsubEv();
      expect(bridge.eventCb).assertNull();
      expect(bridge.stoppedCount).assertEqual(1);

      await client.clearState('/tmp/tsnet-state');
      expect(bridge.lastClearedDir).assertEqual('/tmp/tsnet-state');
    });
  });
}
