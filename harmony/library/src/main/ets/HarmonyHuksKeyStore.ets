import { util } from '@kit.ArkTS';
import { huks } from '@kit.UniversalKeystoreKit';
import { formatTsnetError, TsnetError, TsnetErrorCode } from './TsnetTypes';

const DEFAULT_HUKS_KEY_ALIAS: string = 'tsnet_ohos_state_master_v1';

function utf8Bytes(text: string): Uint8Array {
  const encoder = new util.TextEncoder();
  return encoder.encodeInto(text);
}

/**
 * Hardware-backed HarmonyOS HUKS key derivation helper for encrypting
 * tailscaled.state with AES-256-GCM.
 *
 * The master HMAC-SHA256 key is generated inside HUKS (TEE) and never exported
 * or written to application storage, ensuring copied or cloud-backed-up state
 * files cannot be decrypted on another device.
 */
export class HarmonyHuksKeyStore {
  static async deriveStateKeyBase64(keyAlias: string = DEFAULT_HUKS_KEY_ALIAS): Promise<string> {
    const alias = keyAlias.trim().length > 0 ? keyAlias.trim() : DEFAULT_HUKS_KEY_ALIAS;
    const keyProps: huks.HuksParam[] = [
      { tag: huks.HuksTag.HUKS_TAG_ALGORITHM, value: huks.HuksKeyAlg.HUKS_ALG_HMAC },
      { tag: huks.HuksTag.HUKS_TAG_KEY_SIZE, value: huks.HuksKeySize.HUKS_AES_KEY_SIZE_256 },
      { tag: huks.HuksTag.HUKS_TAG_PURPOSE, value: huks.HuksKeyPurpose.HUKS_KEY_PURPOSE_MAC },
      { tag: huks.HuksTag.HUKS_TAG_DIGEST, value: huks.HuksKeyDigest.HUKS_DIGEST_SHA256 },
    ];

    let handle: number = -1;
    try {
      const exists = await huks.hasKeyItem(alias, { properties: [] });
      if (!exists) {
        await huks.generateKeyItem(alias, { properties: keyProps });
      }
      const session = await huks.initSession(alias, { properties: keyProps });
      handle = session.handle;
      const macInput = utf8Bytes('tsnet-ohos:state-store:v1:' + alias);
      const res = await huks.finishSession(handle, {
        properties: keyProps,
        inData: macInput,
      });
      handle = -1;
      if (!res.outData || res.outData.byteLength !== 32) {
        throw new TsnetError('HUKS returned unexpected key material length', TsnetErrorCode.NATIVE_FAILURE);
      }
      const b64 = new util.Base64Helper();
      return b64.encodeToStringSync(res.outData);
    } catch (e) {
      if (handle >= 0) {
        try {
          await huks.abortSession(handle, { properties: [] });
        } catch {
          // Ignore secondary abort errors.
        }
      }
      if (e instanceof TsnetError) {
        throw e;
      }
      throw new TsnetError('HUKS state key derivation failed: ' + formatTsnetError(e as Object), TsnetErrorCode.NATIVE_FAILURE);
    }
  }

  static async deleteMasterKey(keyAlias: string = DEFAULT_HUKS_KEY_ALIAS): Promise<void> {
    const alias = keyAlias.trim().length > 0 ? keyAlias.trim() : DEFAULT_HUKS_KEY_ALIAS;
    try {
      const exists = await huks.hasKeyItem(alias, { properties: [] });
      if (exists) {
        await huks.deleteKeyItem(alias, { properties: [] });
      }
    } catch (e) {
      throw new TsnetError('HUKS delete master key failed: ' + formatTsnetError(e as Object), TsnetErrorCode.NATIVE_FAILURE);
    }
  }
}
