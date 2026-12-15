import { describe, expect, it } from 'vitest';

import {
  sharedOperations,
  storedTargetLabel,
  targetUnavailable,
  type EditableTarget,
  type RouteModelOption
} from './routeTargetModel.js';

describe('target and model availability', () => {
  const target: EditableTarget = { providerModelId: 'model', priority: 1, weight: 1, timeoutMs: 1000 };
  const model: RouteModelOption = {
    id: 'model',
    providerId: 'provider',
    providerName: 'Provider',
    upstreamModel: 'upstream',
    label: 'Provider model',
    lifecycle: null,
    capabilities: [
      { operation: 'generation', surface: 'openai', mode: 'unary', source: 'certified' },
      { operation: 'embeddings', surface: 'openai', mode: 'unary', source: 'declared' }
    ]
  };

  it('derives only operations shared by all selected targets across modes', () => {
    const second = { ...model, id: 'second', capabilities: [model.capabilities[1]] };
    expect(sharedOperations([target, { ...target, providerModelId: second.id }], [model, second])).toEqual([
      'embeddings'
    ]);
  });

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
