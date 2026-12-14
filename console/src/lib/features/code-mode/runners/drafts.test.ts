import { expect, it } from 'vitest';
import { approvalURL, validateActivation, validatePair } from './drafts.js';
import type { Pair, Result } from './api.js';

it('submits only required public pairing fields and checks placement', () => {
  const pairing: Pair['pairing'] = {
    placement: 'paired',
    provider: 'sample',
    build_digest: 'a'.repeat(64),
    settings_digest: 'b'.repeat(64),
    fingerprint: 'c'.repeat(64)
  };
  const draft = {
    name: 'Local',
    placement: pairing.placement,
    pairing: JSON.stringify({ ...pairing, extra: 'ignored' })
  };
  expect(validatePair('project', draft)).toEqual({
    ok: true,
    value: { project_id: 'project', name: 'Local', pairing }
  });
  expect(
    validatePair('project', { ...draft, pairing: JSON.stringify({ ...pairing, fingerprint: undefined }) }).ok
  ).toBe(false);
  expect(validatePair('project', { ...draft, placement: 'managed' }).ok).toBe(false);
});

it('allows secure and loopback approvals and rejects embedded credentials and remote HTTP', () => {
  expect(approvalURL('http://[::1]:4000/login')?.hostname).toBe('[::1]');
  expect(approvalURL('https://example.test/login')?.hostname).toBe('example.test');
  for (const url of [
    'http://127.0.0.1.example.test',
    'https://user:pass@example.test',
    'javascript:alert(1)',
    '/relative'
  ])
    expect(approvalURL(url)).toBeNull();
});

it('requires an explicit subset of the current protocol’s discovered models', () => {
  const status: Result['status'] = {
    signed_in: true,
    methods: [],
    models: [
      { id: 'one', protocol: 'chat' },
      { id: 'two', protocol: 'messages' }
    ],
    fallback: false,
    usage: false,
    actions: false,
    checkin: false,
    renews: false
  };
  for (const models of [[], ['one', 'two'], ['removed']])
    expect(validateActivation(status, { protocol: 'chat', billing: 'included', models }).ok).toBe(false);
  expect(validateActivation(status, { protocol: 'chat', billing: 'included', models: ['one'] })).toEqual({
    ok: true,
    value: { protocol: 'chat', billing: 'included', models: ['one'] }
  });
});
