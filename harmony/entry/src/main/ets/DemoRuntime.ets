import { common } from '@kit.AbilityKit';
import { HarmonyAppProxy, NativeTsnetBridge, TsnetClient } from '@tsnet/ohos';

export class DemoRuntime {
  private static proxyInstance: HarmonyAppProxy | null = null;
  private static clientInstance: TsnetClient | null = null;
  private static stateDirPath: string = '';

  static init(context: common.UIAbilityContext): void {
    if (DemoRuntime.clientInstance) {
      return;
    }
    DemoRuntime.stateDirPath = context.filesDir + '/tsnet';
    const proxy = new HarmonyAppProxy();
    const client = new TsnetClient(new NativeTsnetBridge(), proxy);
    proxy.startNetworkObserver(() => {
      client.notifyNetworkChange().catch(() => {});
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
    if (DemoRuntime.clientInstance) {
      DemoRuntime.clientInstance.resume().catch(() => {});
    }
  }

  static onBackground(): void {
    if (DemoRuntime.clientInstance) {
      DemoRuntime.clientInstance.pause().catch(() => {});
    }
  }

  static async dispose(): Promise<void> {
    if (DemoRuntime.proxyInstance) {
      DemoRuntime.proxyInstance.stopNetworkObserver();
    }
    if (DemoRuntime.clientInstance) {
      await DemoRuntime.clientInstance.stop().catch(() => {});
    }
    DemoRuntime.proxyInstance = null;
    DemoRuntime.clientInstance = null;
  }
}
