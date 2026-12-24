import { describe, expect, it } from 'vitest';
import {
  buildBatchRouteInput,
  defaultSlugForModel,
  formatBulkPublishSummary,
  slugifyProviderPrefix,
  validateBulkSlugs
} from './bulkPublish.js';

describe('bulkPublish helpers', () => {
  it('slugifies provider names into valid route prefixes', () => {
    expect(slugifyProviderPrefix('OpenAI')).toBe('openai');
    expect(slugifyProviderPrefix('My Anthropic Prod')).toBe('my-anthropic-prod');
    expect(slugifyProviderPrefix('   ', 'openai_compatible')).toBe('openai_compatible');
    expect(slugifyProviderPrefix('!!!')).toBe('provider');
  });

  it('builds default slugs for model_id and provider_prefix formats', () => {
    expect(defaultSlugForModel('gpt-4o', 'model_id', 'OpenAI')).toBe('gpt-4o');
    expect(defaultSlugForModel('gpt-4o', 'provider_prefix', 'OpenAI')).toBe('openai/gpt-4o');
    expect(defaultSlugForModel('invalid slug!', 'model_id', 'OpenAI')).toBe('');
  });

  it('validates empty, malformed, and duplicate slugs within a batch', () => {
    const errors = validateBulkSlugs([
      { id: '1', slug: 'openai/gpt-4o' },
      { id: '2', slug: 'openai/gpt-4o' },
      { id: '3', slug: 'bad slug' },
      { id: '4', slug: '   ' },
      { id: '5', slug: 'openai/o3-mini' }
    ]);
    expect(errors).toEqual({
      '1': 'Duplicate slug in this batch.',
      '2': 'Duplicate slug in this batch.',
      '3': 'Enter a valid route slug.',
      '4': 'Enter a route slug.'
    });
  });

  it('builds CreateRouteDraftInput for a candidate', () => {
    expect(
      buildBatchRouteInput(
        { id: 'm1', providerId: 'p1', providerName: 'OpenAI', upstreamModel: 'gpt-4o', operations: ['generation'] },
        ' openai/gpt-4o ',
        'proj-1'
      )
    ).toEqual({
      slug: 'openai/gpt-4o',
      project_id: 'proj-1',
      operations: ['generation'],
      max_attempts: 2,
      overall_timeout_ms: 120000,
      targets: [{ provider_id: 'p1', provider_model: 'gpt-4o', priority: 1, weight: 100, timeout_ms: 60000 }]
    });
  });

  it('formats publish summaries for created and skipped counts', () => {
    expect(formatBulkPublishSummary({ created: ['a', 'b'], skipped: [] })).toBe('2 routes published.');
    expect(formatBulkPublishSummary({ created: ['a'], skipped: [{ slug: 'b', reason: 'route_exists' }] })).toBe(
      '1 route published (1 existing slug skipped).'
    );
    expect(formatBulkPublishSummary({ created: [], skipped: [{ slug: 'a', reason: 'route_exists' }] })).toBe(
      '1 existing slug was skipped. No new routes were published.'
    );
  });
});
