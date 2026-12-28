import { flushSync } from 'svelte';
import { expect, it, onTestFinished } from 'vitest';
import type { Definition } from '#lib/domain/guardrails/api.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import type { CompareItemResult, Policy } from './api';
import GuardrailEvaluation from './GuardrailEvaluation.svelte';

const definitions: Definition[] = [
  {
    id: 'chk-1',
    project_id: 'project',
    name: 'PII Redactor',
    type: 'builtin.keywords',
    etag: 'chk-1-etag',
    revision_id: 'chk-rev-3',
    revision: 3,
    retired_at: null
  }
];

const policies: Policy[] = [
  {
    id: 'pol-1',
    policy_id: 'pol-1',
    project_id: 'project',
    name: 'Production PII & Secrets',
    revision: 4,
    revision_id: 'pol-rev-4',
    entries: [],
    etag: 'pol-1-etag',
    retired_at: null
  }
];

function makeCompareItem(overrides: Partial<CompareItemResult> = {}): CompareItemResult {
  return {
    blocked: false,
    decisions: [
      {
        guardrail_id: 'chk-1',
        revision: 'chk-rev-3',
        phase: 'input',
        action: 'block',
        outcome: 'passed',
        latency_ms: 12
      }
    ],
    segments: [{ id: 'text', role: 'user', text: 'Sample text' }],
    ...overrides
  };
}

it('keeps comparison results as a region landmark, announces completion in a persistent status element, and ignores Show IDs toggles', async () => {
  const secondRun = Promise.withResolvers<void>();
  onTestFinished(() => secondRun.resolve());

  let callCount = 0;
  serve(
    async (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/guardrails/compare') {
        callCount++;
        const body = (await request.json()) as { targets: unknown[] };
        if (callCount > 1) await secondRun.promise;
        return json({ results: body.targets.map(() => makeCompareItem()) });
      }
      return json({ title: 'unexpected request' }, 404);
    },
    ['configure']
  );

  const { target } = mountWithState(
    GuardrailEvaluation,
    { definitions, policies, canEvaluate: true, initialPolicyRevisionId: 'pol-rev-4' },
    { attach: true }
  );

  const initialStatus = target.querySelector<HTMLParagraphElement>('p.sr-only[role="status"]');
  expect(initialStatus).not.toBeNull();
  expect(initialStatus!.getAttribute('aria-atomic')).toBe('true');
  expect(initialStatus!.textContent).toBe('');
  expect(target.querySelector('section[aria-label="Comparison results"]')).toBeNull();

  const textarea = target.querySelector<HTMLTextAreaElement>('textarea')!;
  setFieldValue(textarea, 'Sample text');
  submitForm(target);

  await eventually(() => {
    expect(target.querySelector('section[aria-label="Comparison results"]')).not.toBeNull();
  });

  const resultsSection = target.querySelector('section[aria-label="Comparison results"]')!;
  expect(resultsSection.getAttribute('role')).toBeNull();
  expect(resultsSection.getAttribute('aria-live')).toBeNull();
  expect(target.querySelector<HTMLParagraphElement>('p.sr-only[role="status"]')).toBe(initialStatus);
  expect(initialStatus!.textContent).toBe('Evaluation complete. 1 target evaluated.');

  expect(resultsSection.textContent).not.toContain('chk-1');
  const showIdsCheckbox = resultsSection.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
  expect(showIdsCheckbox).not.toBeNull();
  showIdsCheckbox.click();
  flushSync();
  expect(resultsSection.textContent).toContain('chk-1');
  expect(initialStatus!.textContent).toBe('Evaluation complete. 1 target evaluated.');

  // Select a second target and re-run to verify busy clears status and plural count announces on completion.
  const checkCheckbox = target.querySelector<HTMLInputElement>('fieldset input[type="checkbox"]')!;
  checkCheckbox.click();
  flushSync();
  submitForm(target);

  await eventually(() => expect(initialStatus!.textContent).toBe(''));
  secondRun.resolve();
  await eventually(() => {
    expect(initialStatus!.textContent).toBe('Evaluation complete. 2 targets evaluated.');
  });

  clickButton(target, 'Clear content');
  expect(target.querySelector('section[aria-label="Comparison results"]')).toBeNull();
  expect(initialStatus!.textContent).toBe('');
});

it('keeps the persistent status element empty when evaluation fails', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/guardrails/compare') {
        return json({ title: 'Evaluation failed', status: 500 }, 500);
      }
      return json({ title: 'unexpected request' }, 404);
    },
    ['configure']
  );

  const { target } = mountWithState(
    GuardrailEvaluation,
    { definitions, policies, canEvaluate: true, initialPolicyRevisionId: 'pol-rev-4' },
    { attach: true }
  );

  const status = target.querySelector<HTMLParagraphElement>('p.sr-only[role="status"]')!;
  expect(status).not.toBeNull();
  expect(status.textContent).toBe('');

  const textarea = target.querySelector<HTMLTextAreaElement>('textarea')!;
  setFieldValue(textarea, 'Sample text');
  submitForm(target);

  await eventually(() => {
    expect(target.querySelector('[role="alert"]')?.textContent).toContain('Evaluation failed');
  });
  expect(status.textContent).toBe('');
});
