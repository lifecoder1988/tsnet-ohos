import { AbilityConstant, UIAbility, Want } from '@kit.AbilityKit';
import { window } from '@kit.ArkUI';
import { DemoRuntime } from '../DemoRuntime';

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
    windowStage.loadContent('pages/Index', () => {});
  }

  onDestroy(): void {
    DemoRuntime.dispose().catch(() => {});
  }
}
