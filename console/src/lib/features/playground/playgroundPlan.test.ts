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
    operationKnown: true,
    route: 'route-a',
    apiKey: '',
    hasAudioFile: false
  };

  it('requires an inference key and audio file for audio translation before enabling Run test', () => {
    expect(resolvePlaygroundPlan({ ...input, operation: 'translation', strict: false })).toMatchObject({
      kind: 'audio',
      submissionError: 'Enter an inference API key for this route.'
    });
    expect(
      resolvePlaygroundPlan({ ...input, operation: 'translation', strict: false, apiKey: 'olp_key' })
    ).toMatchObject({ kind: 'audio', submissionError: 'Choose an audio file to translate.' });
    expect(
      resolvePlaygroundPlan({
        ...input,
        operation: 'translation',
        strict: false,
        apiKey: 'olp_key',
        hasAudioFile: true
      })
    ).toMatchObject({ kind: 'audio', submissionError: null });
  });

  it('supports strict routes in both Basic and Advanced modes once an inference key is entered', () => {
    expect(
      resolvePlaygroundPlan({ ...input, composer: 'basic', operation: 'generation', strict: true, apiKey: '' })
    ).toMatchObject({ kind: 'strict', submissionError: 'Enter an inference API key for this route.' });
    expect(
      resolvePlaygroundPlan({ ...input, composer: 'basic', operation: 'generation', strict: true, apiKey: 'olp_key' })
    ).toMatchObject({ kind: 'strict', submissionError: null });
    expect(
      resolvePlaygroundPlan({
        ...input,
        composer: 'advanced',
        operation: 'generation',
        strict: true,
        apiKey: 'olp_key'
      })
    ).toMatchObject({ kind: 'strict', submissionError: null });
  });

  it('enables public native operations once a route, dialect, and inference key are present', () => {
    expect(
      resolvePlaygroundPlan({
        ...input,
        operation: 'search',
        strict: false,
        nativeDialect: 'tavily-search',
        apiKey: ''
      })
    ).toMatchObject({
      kind: 'native',
      operation: 'search',
      dialect: 'tavily-search',
      submissionError: 'Enter an inference API key for this route.'
    });
    expect(
      resolvePlaygroundPlan({
        ...input,
        operation: 'search',
        strict: false,
        nativeDialect: 'tavily-search',
        apiKey: 'olp_key'
      })
    ).toMatchObject({ kind: 'native', operation: 'search', dialect: 'tavily-search', submissionError: null });
  });

  it('routes classification and scoring to the native client', () => {
    expect(
      resolvePlaygroundPlan({
        ...input,
        operation: 'classification',
        strict: false,
        nativeDialect: '',
        apiKey: 'olp_key'
      })
    ).toMatchObject({
      kind: 'native',
      operation: 'classification',
      dialect: 'tei-classification',
      submissionError: null
    });
    expect(
      resolvePlaygroundPlan({ ...input, operation: 'scoring', strict: false, nativeDialect: '', apiKey: 'olp_key' })
    ).toMatchObject({ kind: 'native', operation: 'scoring', dialect: 'tei-scoring', submissionError: null });
  });

  it('rejects unknown operations on the selected route', () => {
    expect(
      resolvePlaygroundPlan({ ...input, operation: 'ocr', strict: false, operationKnown: false, apiKey: 'olp_key' })
    ).toMatchObject({ kind: 'native', submissionError: 'The route does not offer the ocr operation.' });
  });

  it('keeps standard composer runs ready without an inference key', () => {
    expect(
      resolvePlaygroundPlan({ ...input, composer: 'basic', operation: 'generation', strict: false, apiKey: '' })
    ).toMatchObject({ kind: 'composer', advanced: false, submissionError: null });
  });
});
