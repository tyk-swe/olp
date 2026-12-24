import { describe, expect, it } from 'vitest';
import type { EntityLookup } from '#lib/domain/entityLookup.svelte.js';
import { mountWithState } from '#test/mount.js';
import EntityName from './EntityName.svelte';

function makeLookup(
  entries: Record<string, string> = {},
  state: Partial<Pick<EntityLookup, 'isPending' | 'isEnabled' | 'isError'>> = {}
): EntityLookup {
  const map = new Map(Object.entries(entries));
  return {
    name: (id) => (id ? map.get(id) : undefined),
    isPending: state.isPending ?? false,
    isEnabled: state.isEnabled ?? true,
    isError: state.isError ?? false
  };
}

describe('EntityName', () => {
  it('renders the resolved entity name with the raw UUID as muted secondary detail and tooltip', () => {
    const id = '11111111-1111-4111-8111-111111111111';
    const { target } = mountWithState(EntityName, { id, lookup: makeLookup({ [id]: 'Billing Automation' }) });

    const wrapper = target.querySelector('.entity-name');
    expect(wrapper?.getAttribute('title')).toBe(id);
    expect(target.querySelector('.entity-name-label')?.textContent).toBe('Billing Automation');
    expect(target.querySelector('code.entity-name-id')?.textContent).toBe(id);
  });

  it('renders inline mode as a single label with the raw UUID in the title tooltip', () => {
    const id = '22222222-2222-4222-8222-222222222222';
    const { target } = mountWithState(EntityName, {
      id,
      lookup: makeLookup({ [id]: 'Anthropic Primary' }),
      inline: true
    });

    const wrapper = target.querySelector('.entity-name.is-inline');
    expect(wrapper?.getAttribute('title')).toBe(id);
    expect(target.querySelector('.entity-name-label')?.textContent).toBe('Anthropic Primary');
    expect(target.querySelector('code.entity-name-id')).toBeNull();
  });

  it('falls back to monospace UUID when the entity is missing, pending, errored, or permission-disabled', () => {
    const id = '33333333-3333-4333-8333-333333333333';

    for (const lookup of [
      makeLookup({}),
      makeLookup({}, { isPending: true }),
      makeLookup({}, { isError: true }),
      makeLookup({}, { isEnabled: false })
    ]) {
      const { target } = mountWithState(EntityName, { id, lookup });
      expect(target.querySelector('code.entity-name-fallback')?.textContent).toBe(id);
      expect(target.textContent).not.toMatch(/loading/i);
    }
  });

  it('renders the fallback text when id is null or empty', () => {
    const { target } = mountWithState(EntityName, { id: null, lookup: makeLookup() });
    expect(target.textContent?.trim()).toBe('None');
    expect(target.querySelector('code')).toBeNull();
  });
});
