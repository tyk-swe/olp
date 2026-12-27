import { flushSync } from 'svelte';
import { describe, expect, it } from 'vitest';
import { mountWithState, setFieldValue } from '#test/mount.js';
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

  it('renders claim, role, and remove containers for responsive wrapping and falls back to JSON editor when invalid', () => {
    const initialValue = JSON.stringify([{ claim_value: 'platform-admins', role: 'operator' }]);
    const { target } = mountWithState(
      RoleMappingListField,
      { label: 'Group mappings', claimLabel: 'Group claim value', value: initialValue, showJsonEditor: true },
      { attach: true }
    );
    flushSync();

    const section = target.querySelector('.role-mapping-section');
    expect(section).not.toBeNull();
    const row = section!.querySelector('.mapping-row');
    expect(row).not.toBeNull();
    expect(row!.querySelector('.claim-input input')?.getAttribute('type')).toBe('text');
    expect(row!.querySelector('.role-select select')).not.toBeNull();
    expect(row!.querySelector('.row-remove [data-remove-mapping]')).not.toBeNull();

    const details = target.querySelector<HTMLDetailsElement>('details')!;
    details.open = true;
    details.dispatchEvent(new Event('toggle'));
    flushSync();

    const jsonArea = target.querySelector<HTMLTextAreaElement>('textarea')!;
    expect(jsonArea).not.toBeNull();
    setFieldValue(jsonArea, '{invalid');
    flushSync();
    expect(target.querySelector('.mapping-row')).toBeNull();
    expect(details.open).toBe(true);
  });
});
