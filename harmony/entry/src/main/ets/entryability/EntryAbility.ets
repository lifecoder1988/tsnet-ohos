import { AbilityConstant, UIAbility, Want } from '@kit.AbilityKit';
import { window } from '@kit.ArkUI';
import { BusinessError } from '@kit.BasicServicesKit';
import { hilog } from '@kit.PerformanceAnalysisKit';
import { DemoRuntime } from '../DemoRuntime';

const LOG_DOMAIN: number = 0x7500;
const LOG_TAG: string = 'TsnetDemo';

export default class EntryAbility extends UIAbility {
  onCreate(_want: Want, _launchParam: AbilityConstant.LaunchParam): void {
    DemoRuntime.init(this.context);
  }

  onForeground(): void {
    DemoRuntime.onForeground();
  }

  onBackground(): void {
    DemoRuntime.onBackground();
  }

  onWindowStageCreate(windowStage: window.WindowStage): void {
    windowStage.loadContent('pages/Index', (err: BusinessError) => {
      if (err && err.code) {
        hilog.error(LOG_DOMAIN, LOG_TAG, 'loadContent failed code=%{public}d msg=%{public}s', err.code, err.message);
      }
    });
  }

  async onDestroy(): Promise<void> {
    await DemoRuntime.dispose();
  }
}
