import { describe, expect, it } from 'vitest';
import { buildFeedbackMetadata, FEEDBACK_METADATA_MAX_BYTES, splitFeedbackMetadata } from './feedbackMetadata.js';

describe('feedbackMetadata', () => {
  it('splits metadata.text comment from structured key-value tags', () => {
    const result = splitFeedbackMetadata({
      text: '  Missed refund policy  ',
      category: 'hallucination',
      severity: 'high',
      run: 3
    });
    expect(result.comment).toBe('Missed refund policy');
    expect(result.tags).toEqual([
      { key: 'category', value: 'hallucination' },
      { key: 'severity', value: 'high' },
      { key: 'run', value: '3' }
    ]);
    expect(JSON.parse(result.tagsJson)).toEqual({ category: 'hallucination', severity: 'high', run: 3 });
  });

  it('handles empty or null metadata', () => {
    expect(splitFeedbackMetadata(null)).toEqual({ comment: '', tags: [], tagsJson: '' });
    expect(splitFeedbackMetadata({})).toEqual({ comment: '', tags: [], tagsJson: '' });
  });

  it('builds metadata with comment and tags and omits empty when requested', () => {
    expect(buildFeedbackMetadata('', '', { omitEmpty: true })).toEqual({ ok: true, metadata: undefined });
    expect(buildFeedbackMetadata('', '')).toEqual({ ok: true, metadata: {} });
    expect(buildFeedbackMetadata('  Good answer ', '{"category":"accuracy"}')).toEqual({
      ok: true,
      metadata: { category: 'accuracy', text: 'Good answer' }
    });
  });

  it('rejects invalid JSON tags and metadata exceeding 8192 bytes', () => {
    const invalid = buildFeedbackMetadata('', '[1,2]');
    expect(invalid.ok).toBe(false);

    const oversized = buildFeedbackMetadata('x'.repeat(FEEDBACK_METADATA_MAX_BYTES), '');
    expect(oversized.ok).toBe(false);
    if (!oversized.ok) {
      expect(oversized.error).toContain('8192');
    }
  });
});
