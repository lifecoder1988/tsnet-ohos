import { http } from '@kit.NetworkKit';
import {
  createInitialStatus,
  formatTsnetError,
  HarmonyHuksKeyStore,
  TsnetStatus,
} from '@tsnet/ohos';
import { DemoRuntime } from '../DemoRuntime';

@Entry
@Component
struct Index {
  @State hostname: string = 'ohos-tsnet-demo';
  @State authKey: string = '';
  @State controlUrl: string = '';
  @State testUrl: string = 'http://100.100.100.100/';
  @State status: TsnetStatus = createInitialStatus();
  @State busy: boolean = false;
  @State probing: boolean = false;
  @State probeOutput: string = '';
  @State errorText: string = '';

  private unsubscribe: () => void = () => {};
  private activeProbeReq: http.HttpRequest | null = null;

  aboutToAppear(): void {
    const client = DemoRuntime.client();
    this.status = client.currentStatus();
    this.unsubscribe = client.subscribe((next: TsnetStatus) => {
      this.status = next;
      if (next.state === 'connected') {
        this.errorText = '';
      }
    });
  }

  aboutToDisappear(): void {
    this.unsubscribe();
    if (this.activeProbeReq) {
      this.activeProbeReq.destroy();
      this.activeProbeReq = null;
    }
  }

  private async connect(): Promise<void> {
    if (this.busy) {
      return;
    }
    this.busy = true;
    this.errorText = '';
    const keyToUse = this.authKey.trim();
    this.authKey = '';
    try {
      let stateKeyB64 = '';
      try {
        stateKeyB64 = await HarmonyHuksKeyStore.deriveStateKeyBase64();
      } catch {
        // Fallback cleanly on environments where HUKS TEE is unavailable.
        stateKeyB64 = '';
      }
      await DemoRuntime.client().start({
        stateDir: DemoRuntime.stateDir(),
        hostname: this.hostname.trim().length > 0 ? this.hostname.trim() : 'ohos-tsnet-demo',
        authKey: keyToUse,
        controlUrl: this.controlUrl.trim(),
        ephemeral: true,
        stateEncryptionKeyBase64: stateKeyB64,
        routeMode: 'tailnet_only',
      });
    } catch (e) {
      this.errorText = formatTsnetError(e as Object);
    } finally {
      this.busy = false;
    }
  }

  private async disconnect(): Promise<void> {
    if (this.busy) {
      return;
    }
    this.busy = true;
    this.errorText = '';
    try {
      await DemoRuntime.client().stop();
    } catch (e) {
      this.errorText = formatTsnetError(e as Object);
    } finally {
      this.busy = false;
    }
  }

  private async clearNodeState(): Promise<void> {
    if (this.busy) {
      return;
    }
    this.busy = true;
    this.errorText = '';
    try {
      await DemoRuntime.client().clearState(DemoRuntime.stateDir());
    } catch (e) {
      this.errorText = formatTsnetError(e as Object);
    } finally {
      this.busy = false;
    }
  }

  private async probeViaProxy(): Promise<void> {
    if (this.probing) {
      return;
    }
    const target = this.testUrl.trim();
    if (target.length === 0) {
      return;
    }
    this.probing = true;
    this.probeOutput = 'Requesting via HTTP proxy...';
    const client = http.createHttp();
    this.activeProbeReq = client;
    try {
      const proxy = DemoRuntime.proxy().toHttpProxy();
      const resp = await client.request(target, {
        method: http.RequestMethod.GET,
        connectTimeout: 10000,
        readTimeout: 15000,
        expectDataType: http.HttpDataType.STRING,
        usingProxy: proxy !== null ? proxy : true,
      });
      const body = typeof resp.result === 'string' ? resp.result : '';
      this.probeOutput = 'Proxy HTTP ' + String(resp.responseCode) + '\n' + body.substring(0, 400);
    } catch (e) {
      this.probeOutput = 'Proxy request failed: ' + formatTsnetError(e as Object);
    } finally {
      if (this.activeProbeReq === client) {
        this.activeProbeReq = null;
      }
      client.destroy();
      this.probing = false;
    }
  }

  private async probeDirectFetch(): Promise<void> {
    if (this.probing) {
      return;
    }
    const target = this.testUrl.trim();
    if (target.length === 0) {
      return;
    }
    this.probing = true;
    this.probeOutput = 'Fetching directly over tsnet...';
    try {
      const resp = await DemoRuntime.client().fetch({
        method: 'GET',
        url: target,
        timeoutMs: 15000,
      });
      this.probeOutput = 'Direct Fetch HTTP ' + String(resp.statusCode) + '\n' + resp.bodyText.substring(0, 400);
    } catch (e) {
      this.probeOutput = 'Direct fetch failed: ' + formatTsnetError(e as Object);
    } finally {
      this.probing = false;
    }
  }

  private peerSummaryText(): string {
    if (this.status.peers.length === 0) {
      return '0 peers';
    }
    let online = 0;
    let direct = 0;
    for (let i = 0; i < this.status.peers.length; i++) {
      if (this.status.peers[i].online) {
        online += 1;
      }
      if (this.status.peers[i].direct) {
        direct += 1;
      }
    }
    return String(this.status.peers.length) + ' total (' + String(online) + ' online, ' + String(direct) + ' direct)';
  }

  build() {
    Scroll() {
      Column({ space: 14 }) {
        Text('tsnet-ohos Demo')
          .fontSize(24)
          .fontWeight(FontWeight.Bold)
          .width('100%')

        Text('Embedded userspace Tailscale (WireGuard + gVisor) on HarmonyOS NEXT — zero system VPN required.')
          .fontSize(13)
          .fontColor('#5B6475')
          .width('100%')

        Column({ space: 6 }) {
          Text('State: ' + this.status.state)
            .fontSize(15)
            .fontWeight(FontWeight.Medium)
            .fontColor(this.status.state === 'connected' ? '#137A3A' : '#1E2430')
          Text('Tailnet IP: ' + (this.status.tailnetIp.length > 0 ? this.status.tailnetIp : '—'))
            .fontSize(13)
          Text('Peers: ' + this.peerSummaryText())
            .fontSize(13)
          Text('HTTP Proxy: ' + (this.status.httpProxyAddr.length > 0 ? this.status.httpProxyAddr : '—'))
            .fontSize(13)
          Text('SOCKS5 Proxy: ' + (this.status.socks5ProxyAddr.length > 0 ? this.status.socks5ProxyAddr : '—'))
            .fontSize(13)
          if (this.status.magicDnsSuffix.length > 0) {
            Text('MagicDNS: ' + this.status.magicDnsSuffix)
              .fontSize(13)
          }
          if (this.status.authUrl.length > 0) {
            Text('Auth URL: ' + this.status.authUrl)
              .fontSize(12)
              .fontColor('#1565C0')
          }
          if (this.errorText.length > 0) {
            Text(this.errorText)
              .fontSize(13)
              .fontColor('#C62828')
          } else if (this.status.lastError.length > 0) {
            Text(this.status.lastError)
              .fontSize(13)
              .fontColor('#C62828')
          }
        }
        .width('100%')
        .padding(14)
        .backgroundColor('#FFFFFF')
        .borderRadius(12)
        .alignItems(HorizontalAlign.Start)

        Column({ space: 10 }) {
          TextInput({ text: this.hostname, placeholder: 'Hostname (e.g. ohos-tsnet-demo)' })
            .onChange((v: string) => { this.hostname = v; })
          TextInput({ text: this.authKey, placeholder: 'Tailscale / Headscale Auth Key (tskey-auth-...)' })
            .type(InputType.Password)
            .onChange((v: string) => { this.authKey = v; })
          TextInput({ text: this.controlUrl, placeholder: 'Control URL (optional https://, for Headscale)' })
            .onChange((v: string) => { this.controlUrl = v; })

          Row({ space: 10 }) {
            Button(this.busy ? 'Working...' : 'Connect')
              .layoutWeight(1)
              .enabled(!this.busy)
              .onClick(() => { this.connect(); })
            Button('Disconnect')
              .layoutWeight(1)
              .backgroundColor('#E5E8F0')
              .fontColor('#1E2430')
              .enabled(!this.busy && (this.status.running || this.status.state === 'paused'))
              .onClick(() => { this.disconnect(); })
          }
          .width('100%')

          Button('Clear Local State')
            .width('100%')
            .backgroundColor('#F2F4F8')
            .fontColor('#4A5568')
            .enabled(!this.busy)
            .onClick(() => { this.clearNodeState(); })
        }
        .width('100%')
        .padding(14)
        .backgroundColor('#FFFFFF')
        .borderRadius(12)

        Column({ space: 10 }) {
          Text('Tailnet HTTP Test (Proxy & Direct Fetch)')
            .fontSize(15)
            .fontWeight(FontWeight.Medium)
            .width('100%')
          TextInput({ text: this.testUrl, placeholder: 'https://your-node.tailnet.ts.net/' })
            .onChange((v: string) => { this.testUrl = v; })
          Row({ space: 10 }) {
            Button(this.probing ? 'Working...' : 'Direct tsnet.fetch')
              .layoutWeight(1)
              .enabled(this.status.state === 'connected' && !this.probing)
              .onClick(() => { this.probeDirectFetch(); })
            Button('Via HTTP Proxy')
              .layoutWeight(1)
              .backgroundColor('#E5E8F0')
              .fontColor('#1E2430')
              .enabled(this.status.state === 'connected' && !this.probing)
              .onClick(() => { this.probeViaProxy(); })
          }
          .width('100%')
          if (this.probeOutput.length > 0) {
            Text(this.probeOutput)
              .fontSize(12)
              .fontColor('#2E3645')
              .width('100%')
          }
        }
        .width('100%')
        .padding(14)
        .backgroundColor('#FFFFFF')
        .borderRadius(12)
      }
      .padding({ left: 16, right: 16, top: 20, bottom: 28 })
    }
    .width('100%')
    .height('100%')
    .backgroundColor('#F6F7FB')
  }
}
