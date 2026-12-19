import { describe, expect, it } from 'vitest';
import { ConfigurationDraft } from './configurationDraft.svelte.js';

function draft(lockedKind?: string) {
  return new ConfigurationDraft(
    { kind: 'openai_compatible', auth_mode: 'api_key', profile_id: 'compatible-chat', profile_revision: '1' },
    lockedKind
  );
}

describe('provider configuration draft', () => {
  it('blocks malformed advanced JSON until it is corrected', () => {
    const configuration = draft();
    configuration.source = '{broken';
    expect(configuration.fieldsAvailable).toBe(false);
    expect(configuration.issue).toBeTruthy();
    expect(() => configuration.configuration()).toThrow();
    configuration.source =
      '{"kind":"openai_compatible","auth_mode":"none","profile_id":"compatible-chat","profile_revision":"1"}';
    expect(configuration.issue).toBeNull();
    expect(configuration.configuration().auth_mode).toBe('none');
  });

  it('keeps the kind fixed while editing an existing provider', () => {
    const configuration = draft('openai_compatible');
    configuration.set(['kind'], 'other');
    expect(configuration.issue).toBe('The connector kind is fixed for an existing provider.');
    configuration.set(['kind'], 'openai_compatible');
    expect(configuration.issue).toBeNull();
  });
});
