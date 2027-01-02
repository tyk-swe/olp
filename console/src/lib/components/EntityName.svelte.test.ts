import { flushSync } from 'svelte';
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
  it('renders the resolved entity name with the raw UUID as visible secondary detail without a title tooltip', () => {
    const id = '11111111-1111-4111-8111-111111111111';
    const { target } = mountWithState(EntityName, { id, lookup: makeLookup({ [id]: 'Billing Automation' }) });

    const wrapper = target.querySelector('.entity-name');
    expect(wrapper?.getAttribute('title')).toBeNull();
    expect(target.querySelector('.entity-name-label')?.textContent).toBe('Billing Automation');
    expect(target.querySelector('code.entity-name-id')?.textContent).toBe(id);
  });

  it('can show an inline name in a disclosure without a nested control', () => {
    const { target } = mountWithState(EntityName, {
      id: 'user-1',
      lookup: makeLookup({ 'user-1': 'Clara' }),
      inline: true,
      interactive: false
    });
    expect(target.textContent?.trim()).toBe('Clara');
    expect(target.querySelector('button, [aria-controls]')).toBeNull();
  });

  it('renders inline mode with an accessible TruncatedValue trigger that reveals the raw UUID and dismisses on Escape', () => {
    const id = '22222222-2222-4222-8222-222222222222';
    const { target } = mountWithState(
      EntityName,
      { id, lookup: makeLookup({ [id]: 'Anthropic Primary' }), inline: true },
      { attach: true }
    );

    const wrapper = target.querySelector('.entity-name.is-inline');
    expect(wrapper?.getAttribute('title')).toBeNull();
    expect(target.querySelector('code.entity-name-id')).toBeNull();

    const trigger = target.querySelector<HTMLButtonElement>('button[type="button"]')!;
    expect(trigger.textContent?.trim()).toBe('Anthropic Primary');
    expect(trigger.getAttribute('aria-expanded')).toBe('false');

    const panel = target.querySelector<HTMLDivElement>(`#${trigger.getAttribute('aria-controls')}`)!;
    trigger.focus();
    flushSync(() => trigger.click());

    expect(trigger.getAttribute('aria-expanded')).toBe('true');
    expect(panel.textContent).toContain(id);

    flushSync(() => {
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
    });
    expect(trigger.getAttribute('aria-expanded')).toBe('false');
    expect(document.activeElement).toBe(trigger);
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
