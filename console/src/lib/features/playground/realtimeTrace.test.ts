import { describe, expect, it } from 'vitest';
import { parseRealtimeTrace } from './realtimeTrace';

describe('realtime trace presentation', () => {
  it.each(['{}', '{"events":{}}', 'null', '1'])('requires an event array in %s', (source) => {
    expect(parseRealtimeTrace(source)).toEqual({
      ok: false,
      error: 'Paste a JSON array with at most 50000 native events.'
    });
  });

  it('returns an error value for invalid JSON', () => {
    const result = parseRealtimeTrace('{broken');
    expect(result.ok).toBe(false);
    if (!result.ok) expect(result.error).toBeTruthy();
  });

  it('identifies a non-object event by its position', () => {
    expect(parseRealtimeTrace('[{},null]')).toEqual({ ok: false, error: 'Event 2 must be a JSON object.' });
  });

  it('limits the number of events', () => {
    const allowed = parseRealtimeTrace(JSON.stringify(Array.from({ length: 1025 }, () => ({}))));
    expect(allowed.ok).toBe(true);
    if (allowed.ok) expect(allowed.value).toHaveLength(1025);

    expect(parseRealtimeTrace(JSON.stringify(Array.from({ length: 50001 }, () => ({}))))).toEqual({
      ok: false,
      error: 'Paste a JSON array with at most 50000 native events.'
    });
  });
});
