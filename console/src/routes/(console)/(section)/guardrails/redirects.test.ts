import { describe, expect, it } from 'vitest';
import { load as loadCredentials } from './credentials/+page';
import { load as loadPreview } from './preview/+page';
import { load as loadTry } from './try/+page';

function captureRedirect(fn: () => void): { status: number; location: string } {
  try {
    fn();
  } catch (thrown) {
    return thrown as { status: number; location: string };
  }
  throw new Error('Expected redirect to be thrown');
}

describe('legacy guardrails route redirects', () => {
  it('redirects /guardrails/credentials to /guardrails/checks?credentials=1', () => {
    expect(captureRedirect(loadCredentials)).toEqual({ status: 302, location: '/guardrails/checks?credentials=1' });
  });

  it('redirects /guardrails/preview to /guardrails/policies?test=preview', () => {
    expect(captureRedirect(loadPreview)).toEqual({ status: 302, location: '/guardrails/policies?test=preview' });
  });

  it('redirects /guardrails/try to /guardrails/policies?test=try', () => {
    expect(captureRedirect(loadTry)).toEqual({ status: 302, location: '/guardrails/policies?test=try' });
  });
});
