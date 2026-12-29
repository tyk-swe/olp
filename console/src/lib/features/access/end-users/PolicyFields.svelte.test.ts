import { flushSync } from 'svelte';
import { describe, expect, it } from 'vitest';
import { FIELDS } from '#lib/copy/glossary.js';
import { clickButton, mountWithState } from '#test/mount.js';
import { policyForm } from './policy.js';
import PolicyFields from './PolicyFields.svelte';

describe('PolicyFields end-user hash copy', () => {
  it('renders canonical End-user hash labels and hints without digest wording', () => {
    const form = $state(policyForm());
    form.enabled = true;

    const { target } = mountWithState(PolicyFields, { form, prefix: 'test-policy' });

    const details = [...target.querySelectorAll('details')].find(
      (item) => item.querySelector('summary')?.textContent?.trim() === 'End-user hash overrides and blocking'
    )!;
    expect(details).toBeDefined();
    details.open = true;
    details.dispatchEvent(new Event('toggle'));
    flushSync();

    clickButton(target, 'Add end-user hash override');

    expect(target.textContent).toContain(FIELDS.endUserHash.label);
    expect(target.textContent).toContain(FIELDS.endUserHash.hint);
    expect(target.textContent).toContain('Blocked end-user hashes');
    expect(target.textContent).toContain('Total / lifetime budget');
    expect(target.textContent).toContain('Budget duration');
    expect(target.textContent?.toLowerCase()).not.toContain('digest');
  });
});
