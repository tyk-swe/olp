import { describe, expect, it } from 'vitest';

import { storedTargetLabel, targetUnavailable, type EditableTarget } from './routeTargetModel.js';

describe('target and model availability', () => {
  const target: EditableTarget = { providerModelId: 'model', priority: 1, weight: 1, timeoutMs: 1000 };

  it('retains an unavailable stored target', () => {
    const unavailable = {
      ...target,
      stored: { providerModelId: 'model', providerName: 'Provider', providerModel: 'upstream', available: false }
    };
    expect(storedTargetLabel(unavailable)).toBe('Provider · upstream');
    expect(targetUnavailable(unavailable)).toBe(true);
    expect(storedTargetLabel({ ...unavailable, providerModelId: 'other' })).toBe('Unknown model');
    expect(targetUnavailable({ ...unavailable, providerModelId: 'other' })).toBe(false);
  });
});
