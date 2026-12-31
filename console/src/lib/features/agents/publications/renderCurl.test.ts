import { describe, expect, it } from 'vitest';
import { buildPromptRenderCurl } from './renderCurl.js';

describe('buildPromptRenderCurl', () => {
  it('builds a curl snippet with publication ID, revision, format, and schema variable placeholders', () => {
    const snippet = buildPromptRenderCurl({
      publicationId: 'pub-123',
      revisionId: 'rev-456',
      format: 'openai',
      origin: 'https://console.example.test/',
      variableSchema: {
        type: 'object',
        properties: {
          team: { type: 'string' },
          retries: { type: 'integer' },
          verbose: { type: 'boolean' },
          name: { type: 'string' }
        },
        required: ['name'],
        additionalProperties: false
      }
    });

    expect(snippet).toContain("curl -X POST 'https://console.example.test/api/v1/prompts/pub-123/render'");
    expect(snippet).toContain('-H "Authorization: Bearer $OLP_MANAGEMENT_TOKEN"');
    expect(snippet).toContain('-H "Content-Type: application/json"');
    expect(snippet).toContain('"revision": "rev-456"');
    expect(snippet).toContain('"format": "openai"');
    expect(snippet).toContain('"name": "<name>"');
    expect(snippet).toContain('"team": "<team>"');
    expect(snippet).toContain('"retries": 0');
    expect(snippet).toContain('"verbose": false');
  });

  it('prefers label over revision when label is supplied and omits variables when schema has no properties', () => {
    const snippet = buildPromptRenderCurl({
      publicationId: 'pub-123',
      label: 'production',
      revisionId: 'rev-ignored',
      origin: 'https://console.example.test'
    });

    expect(snippet).toContain('"label": "production"');
    expect(snippet).not.toContain('"revision"');
    expect(snippet).toContain('"format": "canonical"');
    expect(snippet).not.toContain('"variables"');
  });
});
