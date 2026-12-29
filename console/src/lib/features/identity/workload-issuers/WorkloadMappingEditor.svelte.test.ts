import { flushSync, tick } from 'svelte';
import { describe, expect, it } from 'vitest';
import { mountWithState } from '#test/mount.js';
import WorkloadMappingEditor from './WorkloadMappingEditor.svelte';

describe('WorkloadMappingEditor focus handoff', () => {
  it('restores focus when removing claim matches (scoped to the parent rule card) and mapping rules', async () => {
    const initialValue = JSON.stringify([
      {
        name: 'rule-1',
        match: { '/sub': 'repo:org/a', '/ref': 'refs/heads/main' },
        project_id: 'proj-1',
        limit_template: 'worker',
        route_groups: ['generation'],
        scopes: ['inference'],
        allow_provider_state: false
      },
      {
        name: 'rule-2',
        match: { '/sub': 'repo:org/b' },
        project_id: 'proj-2',
        limit_template: 'worker',
        route_groups: ['generation'],
        scopes: ['inference'],
        allow_provider_state: false
      }
    ]);

    const { target } = mountWithState(WorkloadMappingEditor, { value: initialValue }, { attach: true });
    flushSync();

    const cards = () => target.querySelectorAll<HTMLElement>('.rule-card');
    expect(cards()).toHaveLength(2);

    // 1. Removing first claim match in card 1 focuses the remaining match's Remove button in card 1
    const card1Matches = () => cards()[0]!.querySelectorAll<HTMLButtonElement>('[data-remove-match]');
    expect(card1Matches()).toHaveLength(2);

    card1Matches()[0]!.focus();
    card1Matches()[0]!.click();
    flushSync();
    await Promise.resolve();

    expect(card1Matches()).toHaveLength(1);
    expect(document.activeElement).toBe(card1Matches()[0]);

    // 2. Removing the last claim match in card 1 falls back to card 1's Add claim match button (not card 2's match button)
    card1Matches()[0]!.focus();
    card1Matches()[0]!.click();
    flushSync();
    await Promise.resolve();

    expect(card1Matches()).toHaveLength(0);
    expect(document.activeElement).toBe(cards()[0]!.querySelector<HTMLButtonElement>('[data-add-match]'));

    // 3. Removing rule 1 focuses rule 2's Remove button
    const ruleRemoveButtons = () => target.querySelectorAll<HTMLButtonElement>('[data-remove-rule]');
    expect(ruleRemoveButtons()).toHaveLength(2);

    ruleRemoveButtons()[0]!.focus();
    ruleRemoveButtons()[0]!.click();
    flushSync();
    await Promise.resolve();

    expect(ruleRemoveButtons()).toHaveLength(1);
    expect(document.activeElement).toBe(ruleRemoveButtons()[0]);

    // 4. Removing the final rule falls back to + Add mapping
    ruleRemoveButtons()[0]!.focus();
    ruleRemoveButtons()[0]!.click();
    flushSync();
    await Promise.resolve();

    expect(ruleRemoveButtons()).toHaveLength(0);
    expect(document.activeElement).toBe(target.querySelector<HTMLButtonElement>('[data-add-rule]'));
  });

  it('inserts claim pointer presets, shows visible column labels, and avoids duplicating existing pointers', async () => {
    const initialValue = JSON.stringify([
      {
        name: 'build',
        match: { '/repository': 'tyk-swe/olp' },
        project_id: 'custom-project-uuid',
        limit_template: 'custom-template',
        route_groups: ['generation', 'custom-group'],
        scopes: ['inference'],
        allow_provider_state: false
      }
    ]);

    const { target } = mountWithState(WorkloadMappingEditor, { value: initialValue }, { attach: true });
    flushSync();

    const card = target.querySelector<HTMLElement>('.rule-card')!;
    const headers = card.querySelector('.match-headers');
    expect(headers?.textContent).toContain('Claim pointer');
    expect(headers?.textContent).toContain('Expected value');

    // Clicking an unused preset appends a new match row and focuses its expected value input
    const refChip = card.querySelector<HTMLButtonElement>('[data-claim-preset="/ref"]')!;
    refChip.click();
    flushSync();
    await tick();

    const jsonTextarea = target.querySelector<HTMLTextAreaElement>('textarea[rows="17"]')!;
    expect(JSON.parse(jsonTextarea.value)[0].match).toEqual({ '/repository': 'tyk-swe/olp', '/ref': '' });
    expect((document.activeElement as HTMLInputElement).placeholder).toBe('example/repository');

    // Adding an empty match row and clicking a preset populates that empty row instead of creating a third empty one
    card.querySelector<HTMLButtonElement>('[data-add-match]')!.click();
    flushSync();
    const k8sChip = card.querySelector<HTMLButtonElement>('[data-claim-preset="/kubernetes.io/namespace"]')!;
    k8sChip.click();
    flushSync();
    await tick();

    expect(card.querySelectorAll('.match-row')).toHaveLength(3);
    expect(JSON.parse(jsonTextarea.value)[0].match).toEqual({
      '/repository': 'tyk-swe/olp',
      '/ref': '',
      '/kubernetes.io/namespace': ''
    });

    // Clicking an already-present preset focuses its expected value without duplicating the row
    const repoChip = card.querySelector<HTMLButtonElement>('[data-claim-preset="/repository"]')!;
    repoChip.click();
    flushSync();
    await tick();

    expect(card.querySelectorAll('.match-row')).toHaveLength(3);
    expect((document.activeElement as HTMLInputElement).value).toBe('tyk-swe/olp');

    // Preserves custom/unknown project_id, limit_template, and route_groups in serialized JSON
    expect(JSON.parse(jsonTextarea.value)[0]).toEqual(
      expect.objectContaining({
        project_id: 'custom-project-uuid',
        limit_template: 'custom-template',
        route_groups: ['generation', 'custom-group']
      })
    );
  });
});
