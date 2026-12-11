import { common } from '@kit.AbilityKit';
import { hilog } from '@kit.PerformanceAnalysisKit';
import { formatTsnetError, HarmonyAppProxy, NativeTsnetBridge, TsnetClient } from '@tsnet/ohos';

const LOG_DOMAIN: number = 0x7500;
const LOG_TAG: string = 'TsnetDemo';
const BACKGROUND_PAUSE_GRACE_MS: number = 20000;

export class DemoRuntime {
  private static proxyInstance: HarmonyAppProxy | null = null;
  private static clientInstance: TsnetClient | null = null;
  private static stateDirPath: string = '';

  static init(context: common.UIAbilityContext): void {
    if (DemoRuntime.clientInstance) {
      return;
    }
    const appCtx = context.getApplicationContext();
    DemoRuntime.stateDirPath = appCtx.filesDir + '/tsnet';
    const proxy = new HarmonyAppProxy();
    const client = new TsnetClient(new NativeTsnetBridge(), proxy);
    proxy.startNetworkObserver(() => {
      client.notifyNetworkChange().catch((e: Object) => {
        hilog.warn(LOG_DOMAIN, LOG_TAG, 'notifyNetworkChange failed: %{public}s', formatTsnetError(e));
      });
    });
    DemoRuntime.proxyInstance = proxy;
    DemoRuntime.clientInstance = client;
  }

  static client(): TsnetClient {
    if (!DemoRuntime.clientInstance) {
      throw new Error('DemoRuntime not initialized');
    }
    return DemoRuntime.clientInstance;
  }

  static proxy(): HarmonyAppProxy {
    if (!DemoRuntime.proxyInstance) {
      throw new Error('DemoRuntime not initialized');
    }
    return DemoRuntime.proxyInstance;
  }

  static stateDir(): string {
    return DemoRuntime.stateDirPath;
  }

  static onForeground(): void {
    const client = DemoRuntime.clientInstance;
    if (client) {
      client.cancelScheduledPause();
      client.resume().catch((e: Object) => {
        hilog.warn(LOG_DOMAIN, LOG_TAG, 'resume failed: %{public}s', formatTsnetError(e));
      });
    }
  }

  static onBackground(): void {
    const client = DemoRuntime.clientInstance;
    if (client) {
      client.schedulePause(BACKGROUND_PAUSE_GRACE_MS);
    }
  }

  static async dispose(): Promise<void> {
    const proxy = DemoRuntime.proxyInstance;
    const client = DemoRuntime.clientInstance;
    DemoRuntime.proxyInstance = null;
    DemoRuntime.clientInstance = null;

    if (proxy) {
      proxy.stopNetworkObserver();
    }
    if (client) {
      try {
        await client.dispose();
      } catch (e) {
        hilog.warn(LOG_DOMAIN, LOG_TAG, 'dispose failed: %{public}s', formatTsnetError(e as Object));
      }
    }
  }
}
