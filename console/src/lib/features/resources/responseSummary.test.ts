import { describe, expect, it } from 'vitest';
import { summarizeResourceResponse } from './responseSummary';

describe('summarizeResourceResponse', () => {
  it('extracts prioritized structured fields from JSON payloads', () => {
    const items = summarizeResourceResponse(
      JSON.stringify({
        id: 'agent_resource_8f2a9c10',
        state: 'active',
        model: 'gemini-2.5-pro',
        bytes: 2048,
        created_at: '2026-04-01T12:00:00Z',
        description: 'Support agent'
      })
    );
    expect(items.map((item) => item.key)).toEqual(['state', 'id', 'model', 'description', 'bytes', 'created_at']);
    expect(items[0]).toMatchObject({ label: 'State', value: 'Active', badge: true, tone: 'success' });
    expect(items[1]).toMatchObject({ label: 'ID', value: 'agent_resource_8f2a9c10', mono: true });
    expect(items[4]).toMatchObject({ label: 'Size', value: '2,048 bytes' });
  });

  it('returns an empty list for empty or non-JSON responses', () => {
    expect(summarizeResourceResponse('')).toEqual([]);
    expect(summarizeResourceResponse('plain text')).toEqual([]);
    expect(summarizeResourceResponse('[1, 2, 3]')).toEqual([]);
  });
});
