import tsnetNapi from 'libtsnet_ohos_napi.so';
import { TsnetNativeBridge } from './TsnetTypes';

export class NativeTsnetBridge implements TsnetNativeBridge {
  start(configJson: string): Promise<string> {
    return tsnetNapi.start(configJson);
  }

  status(): Promise<string> {
    return tsnetNapi.status();
  }

  notifyNetworkChange(): Promise<string> {
    return tsnetNapi.notifyNetworkChange();
  }

  pause(): Promise<string> {
    return tsnetNapi.pause();
  }

  resume(): Promise<string> {
    return tsnetNapi.resume();
  }

  clearState(): Promise<string> {
    return tsnetNapi.clearState();
  }

  stop(): Promise<string> {
    return tsnetNapi.stop();
  }
}
