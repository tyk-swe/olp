import { describe, expect, it } from 'vitest';
import {
  buildPlaygroundReplayHref,
  normalizePlaygroundOperation,
  normalizePlaygroundSurface,
  resolvePlaygroundInitialParams
} from './playgroundParams';

describe('normalizePlaygroundSurface', () => {
  it('maps canonical and dialect surface names to supported Playground surfaces', () => {
    expect(normalizePlaygroundSurface('openai')).toBe('openai');
    expect(normalizePlaygroundSurface('openai-chat')).toBe('openai');
    expect(normalizePlaygroundSurface('openai-responses')).toBe('openai');
    expect(normalizePlaygroundSurface('anthropic')).toBe('anthropic');
    expect(normalizePlaygroundSurface('anthropic-messages')).toBe('anthropic');
    expect(normalizePlaygroundSurface('gemini')).toBe('gemini');
    expect(normalizePlaygroundSurface('gemini-generate-content')).toBe('gemini');
    expect(normalizePlaygroundSurface('  Anthropic  ')).toBe('anthropic');
  });

  it('returns null for unsupported or empty surfaces', () => {
    expect(normalizePlaygroundSurface('native')).toBeNull();
    expect(normalizePlaygroundSurface('bedrock')).toBeNull();
    expect(normalizePlaygroundSurface('bedrock-converse')).toBeNull();
    expect(normalizePlaygroundSurface('')).toBeNull();
    expect(normalizePlaygroundSurface(null)).toBeNull();
    expect(normalizePlaygroundSurface(undefined)).toBeNull();
  });
});

describe('normalizePlaygroundOperation', () => {
  it('maps supported composer operations and chat aliases', () => {
    expect(normalizePlaygroundOperation('generation')).toBe('generation');
    expect(normalizePlaygroundOperation('chat.completions')).toBe('generation');
    expect(normalizePlaygroundOperation('embeddings')).toBe('embeddings');
    expect(normalizePlaygroundOperation('rerank')).toBe('rerank');
    expect(normalizePlaygroundOperation('token_count')).toBe('token_count');
    expect(normalizePlaygroundOperation('decision')).toBe('decision');
    expect(normalizePlaygroundOperation('moderation')).toBe('moderation');
    expect(normalizePlaygroundOperation('ocr')).toBe('ocr');
    expect(normalizePlaygroundOperation('search')).toBe('search');
    expect(normalizePlaygroundOperation('classification')).toBe('classification');
    expect(normalizePlaygroundOperation('scoring')).toBe('scoring');
    expect(normalizePlaygroundOperation('translation')).toBe('translation');
  });

  it('returns null for unsupported or empty operations', () => {
    expect(normalizePlaygroundOperation('realtime')).toBeNull();
    expect(normalizePlaygroundOperation('passthrough')).toBeNull();
    expect(normalizePlaygroundOperation('image_generation')).toBeNull();
    expect(normalizePlaygroundOperation('')).toBeNull();
    expect(normalizePlaygroundOperation(undefined)).toBeNull();
  });
});

describe('resolvePlaygroundInitialParams', () => {
  it('hydrates basic composer for generation requests on supported surfaces', () => {
    expect(
      resolvePlaygroundInitialParams({ route: ' support-chat ', surface: 'anthropic', operation: 'generation' })
    ).toEqual({
      route: 'support-chat',
      composer: 'basic',
      operation: 'generation',
      surface: 'anthropic',
      templateKey: null
    });
  });

  it('switches to advanced composer with matching template for non-generation operations', () => {
    expect(resolvePlaygroundInitialParams({ route: 'embed-prod', surface: 'native', operation: 'embeddings' })).toEqual(
      {
        route: 'embed-prod',
        composer: 'advanced',
        operation: 'embeddings',
        surface: 'openai',
        templateKey: 'embeddings'
      }
    );
  });

  it('preserves Anthropic and Gemini surfaces for token_count in advanced composer', () => {
    expect(
      resolvePlaygroundInitialParams({ route: 'count-route', surface: 'gemini', operation: 'token_count' })
    ).toEqual({
      route: 'count-route',
      composer: 'advanced',
      operation: 'token_count',
      surface: 'gemini',
      templateKey: 'token-count'
    });
  });

  it('falls back safely to basic generation on openai when surface or operation is unsupported', () => {
    expect(
      resolvePlaygroundInitialParams({ route: 'passthrough-route', surface: 'bedrock', operation: 'passthrough' })
    ).toEqual({
      route: 'passthrough-route',
      composer: 'basic',
      operation: 'generation',
      surface: 'openai',
      templateKey: null
    });
  });
});

describe('buildPlaygroundReplayHref', () => {
  it('builds a bounded query string with route, surface, and operation', () => {
    expect(
      buildPlaygroundReplayHref('/playground', { route: 'support-chat', surface: 'anthropic', operation: 'generation' })
    ).toBe('/playground?route=support-chat&surface=anthropic&operation=generation');
  });

  it('normalizes dialect surfaces and omits empty parameters', () => {
    expect(
      buildPlaygroundReplayHref('/playground', {
        route: 'chat-prod',
        surface: 'openai-chat',
        operation: 'chat.completions'
      })
    ).toBe('/playground?route=chat-prod&surface=openai&operation=generation');

    expect(buildPlaygroundReplayHref('/playground', { route: '', surface: 'native', operation: 'embeddings' })).toBe(
      '/playground?surface=native&operation=embeddings'
    );
  });

  it('includes replay_request_id when provided and resolves it back without prompt text', () => {
    const reqId = '123e4567-e89b-12d3-a456-426614174000';
    expect(
      buildPlaygroundReplayHref('/playground', {
        route: 'support-chat',
        surface: 'anthropic',
        operation: 'generation',
        replayRequestId: reqId
      })
    ).toBe(`/playground?route=support-chat&surface=anthropic&operation=generation&replay_request_id=${reqId}`);

    expect(
      resolvePlaygroundInitialParams({
        route: 'support-chat',
        surface: 'anthropic',
        operation: 'generation',
        replayRequestId: ` ${reqId} `
      })
    ).toEqual({
      route: 'support-chat',
      composer: 'basic',
      operation: 'generation',
      surface: 'anthropic',
      templateKey: null,
      replayRequestId: reqId
    });
  });
});
