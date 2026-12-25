import { flushSync } from 'svelte';
import { describe, expect, it } from 'vitest';
import { mountWithState } from '#test/mount.js';
import RoleMappingListField from './RoleMappingListField.svelte';

describe('RoleMappingListField focus handoff', () => {
  it('moves focus to the adjacent Remove button and falls back to + Add mapping on last removal', async () => {
    const initialValue = JSON.stringify([
      { claim_value: 'owners', role: 'owner' },
      { claim_value: 'devs', role: 'operator' },
      { claim_value: 'auditors', role: 'viewer' }
    ]);
    const { target } = mountWithState(
      RoleMappingListField,
      { label: 'Group role mappings', value: initialValue },
      { attach: true }
    );
    flushSync();

    const removeButtons = () => target.querySelectorAll<HTMLButtonElement>('[data-remove-mapping]');
    expect(removeButtons()).toHaveLength(3);

    // Removing first row focuses the new first row's Remove button
    removeButtons()[0]!.focus();
    removeButtons()[0]!.click();
    flushSync();
    await Promise.resolve();

    expect(removeButtons()).toHaveLength(2);
    expect(document.activeElement).toBe(removeButtons()[0]);

    // Removing last row focuses the previous remaining row's Remove button
    removeButtons()[1]!.focus();
    removeButtons()[1]!.click();
    flushSync();
    await Promise.resolve();

    expect(removeButtons()).toHaveLength(1);
    expect(document.activeElement).toBe(removeButtons()[0]);

    // Removing the final row falls back to + Add mapping
    removeButtons()[0]!.focus();
    removeButtons()[0]!.click();
    flushSync();
    await Promise.resolve();

    expect(removeButtons()).toHaveLength(0);
    const addButton = target.querySelector<HTMLButtonElement>('[data-add-mapping]')!;
    expect(document.activeElement).toBe(addButton);
  });
});
