export const start: (configJson: string) => Promise<string>;
export const status: () => Promise<string>;
export const notifyNetworkChange: () => Promise<string>;
export const pause: () => Promise<string>;
export const resume: () => Promise<string>;
export const clearState: (stateDir?: string) => Promise<string>;
export const stop: () => Promise<string>;
