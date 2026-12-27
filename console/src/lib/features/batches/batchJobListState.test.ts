import { describe, expect, it } from 'vitest';
import { batchJobFilters, batchJobPending, batchJobTone } from './batchJobListState.js';

describe('batchJobListState', () => {
  it('maps batch states to semantic tones', () => {
    expect(batchJobTone('completed')).toBe('success');
    expect(batchJobTone('ended')).toBe('success');
    expect(batchJobTone('failed')).toBe('danger');
    expect(batchJobTone('cancelled')).toBe('danger');
    expect(batchJobTone('expired')).toBe('danger');
    expect(batchJobTone('in_progress')).toBe('warning');
    expect(batchJobTone('validating')).toBe('warning');
  });

  it('detects pending jobs', () => {
    expect(batchJobPending({ state: 'in_progress', settlement_state: 'open' })).toBe(true);
    expect(batchJobPending({ state: 'completed', settlement_state: 'open' })).toBe(true);
    expect(batchJobPending({ state: 'completed', settlement_state: 'closed' })).toBe(false);
    expect(batchJobPending({ state: 'failed', settlement_state: 'uncertain' })).toBe(false);
  });

  it('builds filter queries with page size', () => {
    const query = batchJobFilters({ route: 'gpt-batch', jobState: 'in_progress', apiKeyId: '', providerId: '' });
    expect(query).toEqual({ route: 'gpt-batch', state: 'in_progress', limit: 25 });
  });
});
