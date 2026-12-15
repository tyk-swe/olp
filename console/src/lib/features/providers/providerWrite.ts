import type { Provider } from '#lib/domain/providers/api.js';
import type { ProviderChangeReceipt } from './providerChanges';

export type ProviderWrite = {
  readonly refresh: () => Promise<void>;
  readonly writable: () => Provider | undefined;
  readonly run: <T>(label: string, action: (isCurrent: () => boolean) => Promise<T>) => Promise<T | undefined>;
  readonly observe: (receipt: ProviderChangeReceipt, isCurrent: () => boolean) => Promise<void>;
};

export function activationReceipt(
  providerId: string,
  notice: string,
  snapshot?: ProviderChangeReceipt['snapshot']
): ProviderChangeReceipt {
  return { change: { kind: 'activation', id: providerId }, notice, snapshot };
}
