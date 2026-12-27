import { describe, expect, it } from 'vitest';
import { clearTestParamTarget, parseTestDrawerMode } from './testDrawerUrl.svelte.js';

describe('parseTestDrawerMode', () => {
  it('returns preview or try for supported test query values', () => {
    expect(parseTestDrawerMode(new URLSearchParams('test=preview'))).toBe('preview');
    expect(parseTestDrawerMode(new URLSearchParams('test=try'))).toBe('try');
  });

  it('returns null when the test query parameter is missing or invalid', () => {
    expect(parseTestDrawerMode(new URLSearchParams())).toBeNull();
    expect(parseTestDrawerMode(new URLSearchParams('credentials=1'))).toBeNull();
    expect(parseTestDrawerMode(new URLSearchParams('test='))).toBeNull();
    expect(parseTestDrawerMode(new URLSearchParams('test=evaluate'))).toBeNull();
    expect(parseTestDrawerMode(new URLSearchParams('test=PREVIEW'))).toBeNull();
  });
});

describe('clearTestParamTarget', () => {
  it('returns null when the test query parameter is absent', () => {
    expect(clearTestParamTarget('attachments', new URLSearchParams())).toBeNull();
    expect(clearTestParamTarget('checks', new URLSearchParams('credentials=1'))).toBeNull();
    expect(clearTestParamTarget('policies', new URLSearchParams('foo=bar'))).toBeNull();
  });

  it('returns the bare tab path when test is the only query parameter', () => {
    expect(clearTestParamTarget('attachments', new URLSearchParams('test=preview'))).toBe('guardrails/attachments');
    expect(clearTestParamTarget('checks', new URLSearchParams('test=try'))).toBe('guardrails/checks');
    expect(clearTestParamTarget('policies', new URLSearchParams('test=invalid'))).toBe('guardrails/policies');
    expect(clearTestParamTarget('policies', new URLSearchParams('test='))).toBe('guardrails/policies');
  });

  it('strips all test parameters while preserving sibling query parameters', () => {
    expect(clearTestParamTarget('checks', new URLSearchParams('credentials=1&test=preview'))).toBe(
      'guardrails/checks?credentials=1'
    );
    expect(clearTestParamTarget('attachments', new URLSearchParams('test=preview&foo=1&test=try&bar=2'))).toBe(
      'guardrails/attachments?foo=1&bar=2'
    );
  });
});
