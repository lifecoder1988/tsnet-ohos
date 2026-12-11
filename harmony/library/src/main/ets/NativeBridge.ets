import tsnetNapi from 'libtsnet_ohos_napi.so';
import { formatTsnetError, TsnetError, TsnetErrorCode, TsnetNativeBridge } from './TsnetTypes';

function wrapNativePromise(promise: Promise<string>): Promise<string> {
  return promise.catch((err: Object) => {
    if (err instanceof TsnetError) {
      throw err;
    }
    throw new TsnetError(formatTsnetError(err), TsnetErrorCode.NATIVE_FAILURE);
  });
}

export class NativeTsnetBridge implements TsnetNativeBridge {
  start(configJson: string): Promise<string> {
    return wrapNativePromise(tsnetNapi.start(configJson));
  }

  status(): Promise<string> {
    return wrapNativePromise(tsnetNapi.status());
  }

  notifyNetworkChange(): Promise<string> {
    return wrapNativePromise(tsnetNapi.notifyNetworkChange());
  }

  pause(): Promise<string> {
    return wrapNativePromise(tsnetNapi.pause());
  }

  resume(): Promise<string> {
    return wrapNativePromise(tsnetNapi.resume());
  }

  fetch(requestJson: string): Promise<string> {
    return wrapNativePromise(tsnetNapi.fetch(requestJson));
  }

  openForward(targetAddr: string): Promise<string> {
    return wrapNativePromise(tsnetNapi.openForward(targetAddr));
  }

  closeForward(forwardId: string): Promise<string> {
    return wrapNativePromise(tsnetNapi.closeForward(forwardId));
  }

  clearState(stateDir?: string): Promise<string> {
    if (stateDir !== undefined && stateDir.trim().length > 0) {
      return wrapNativePromise(tsnetNapi.clearState(stateDir.trim()));
    }
    return wrapNativePromise(tsnetNapi.clearState());
  }

  stop(): Promise<string> {
    return wrapNativePromise(tsnetNapi.stop());
  }

  setEventCallback(callback: ((eventJson: string) => void) | null): void {
    tsnetNapi.setEventCallback(callback);
  }
}
