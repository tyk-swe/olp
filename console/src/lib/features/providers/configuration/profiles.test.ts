import { describe, expect, it } from 'vitest';
import type { ProviderProfilePlugin } from './providerProfiles.js';
import { providerProfile } from '#lib/features/providers/test/fixtures.js';
import { dialectSurface, operationFields, pluginProfileGroups, vendorSpeaks } from './profiles.js';

const plugin: ProviderProfilePlugin = { digest: 'digest-a', name: 'Connector', version: '1' };
const profile = providerProfile({
  hosting: 'custom',
  id: 'profile-a',
  kind: 'plugin',
  label: 'Profile A',
  plugin,
  revision: 'revision-a',
  transport: 'plugin'
});

describe('provider profiles', () => {
  it('groups plugin profiles by build while preserving catalog order', () => {
    const second = { ...profile, id: 'profile-b' };
    const other = { ...profile, id: 'profile-c', plugin: { ...plugin, digest: 'digest-b' } };
    expect(
      pluginProfileGroups([{ ...profile, kind: 'builtin' }, profile, other, second, { ...profile, plugin: undefined }])
    ).toEqual([
      { plugin, profiles: [profile, second] },
      { plugin: other.plugin, profiles: [other] }
    ]);
  });

  it('limits generation profiles to vendor-supported dialects', () => {
    expect(vendorSpeaks(profile, ['openai-chat'])).toBe(true);
    expect(vendorSpeaks(profile, ['anthropic-messages'])).toBe(false);
    expect(vendorSpeaks(profile, [])).toBe(true);
    expect(vendorSpeaks(profile, undefined)).toBe(true);
    expect(vendorSpeaks({ dialect: 'embeddings' }, [])).toBe(true);
  });

  it.each([
    ['anthropic-messages', 'anthropic'],
    ['gemini-generate-content', 'gemini'],
    ['openai-responses', 'openai'],
    [undefined, 'openai']
  ] as const)('uses the native surface for %s', (dialect, surface) => {
    expect(dialectSurface(dialect)).toBe(surface);
  });

  it('uses the selected operation schema for configuration fields', () => {
    const configured = {
      ...profile,
      default_schemas: {
        generation: { properties: { values: { properties: { temperature: { type: 'number' } } } } },
        embeddings: { properties: { values: { properties: { dimensions: { type: 'integer' } } } } }
      }
    };
    expect(operationFields(configured, 'generation')).toEqual({ temperature: { type: 'number' } });
    expect(operationFields(configured, 'embeddings')).toEqual({ dimensions: { type: 'integer' } });
    expect(operationFields(configured, 'unknown')).toEqual({});
  });
});
