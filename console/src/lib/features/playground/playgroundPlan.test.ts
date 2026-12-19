import { describe, expect, it } from 'vitest';
import { resolvePlaygroundPlan } from './playgroundPlan';

describe('playground execution plans', () => {
  const input = {
    composer: 'advanced' as const,
    operation: 'embeddings' as const,
    surface: 'openai' as const,
    strict: true,
    template: '',
    nativeDialect: 'openai-embeddings',
    inspectDialect: '',
    stream: true,
    operationKnown: true
  };

  it('routes audio translation to the upload form', () => {
    expect(resolvePlaygroundPlan({ ...input, operation: 'translation', strict: false })).toMatchObject({
      kind: 'audio',
      submissionError: 'Use the audio upload form below.'
    });
  });
});
