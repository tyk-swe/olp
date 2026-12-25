import { flushSync, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished } from 'vitest';
import type { Destination } from '#lib/features/notifications/api.js';
import { mountWithState } from '#test/mount.js';
import InlineThresholdAlerts from './InlineThresholdAlerts.svelte';
import type { InlineAlertRow } from './inlineAlerts';

const destinations: Destination[] = [
  {
    id: 'dest-1',
    name: 'Ops Slack',
    type: 'webhook',
    url: 'https://hooks.example.test/ops',
    configuration: {},
    enabled: true,
    etag: 'etag-1',
    project_id: null,
    project_name: null,
    secret_configured: false,
    created_by: 'user-1',
    created_by_email: 'ops@example.test',
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z'
  }
];

describe('InlineThresholdAlerts focus handoff', () => {
  it('moves focus to the next remove button and falls back to + Add alert when the last row is removed', async () => {
    const props = $state({
      rows: [
        { key: 'a1', window_kind: 'day', threshold_percent: '50', destination_id: 'dest-1' },
        { key: 'a2', window_kind: 'month', threshold_percent: '80', destination_id: 'dest-1' },
        { key: 'a3', window_kind: 'month', threshold_percent: '95', destination_id: 'dest-1' }
      ] as InlineAlertRow[],
      destinations
    });
    const { target } = mountWithState(InlineThresholdAlerts, props, { attach: true });

    const removeButtons = () => target.querySelectorAll<HTMLButtonElement>('.remove-button');
    expect(removeButtons()).toHaveLength(3);

    // Removing the middle row focuses the new item at index 1
    removeButtons()[1]!.focus();
    removeButtons()[1]!.click();
    flushSync();
    await Promise.resolve();

    expect(removeButtons()).toHaveLength(2);
    expect(document.activeElement).toBe(removeButtons()[1]);

    // Removing the last row focuses the previous remaining remove button
    removeButtons()[1]!.focus();
    removeButtons()[1]!.click();
    flushSync();
    await Promise.resolve();

    expect(removeButtons()).toHaveLength(1);
    expect(document.activeElement).toBe(removeButtons()[0]);

    // Removing the only remaining row falls back to + Add alert
    removeButtons()[0]!.focus();
    removeButtons()[0]!.click();
    flushSync();
    await Promise.resolve();

    expect(removeButtons()).toHaveLength(0);
    const addButton = target.querySelector<HTMLButtonElement>('[data-add-alert]')!;
    expect(document.activeElement).toBe(addButton);
  });
});

describe('InlineThresholdAlerts', () => {
  it('renders a semantic section landmark labelled by the Threshold alerts heading', () => {
    const target = document.createElement('div');
    const component = mount(InlineThresholdAlerts, {
      target,
      props: {
        rows: [],
        destinations: [{ id: 'dest-1', name: 'Ops Slack', kind: 'slack', scope: 'org', enabled: true } as never]
      }
    });
    onTestFinished(() => unmount(component));

    const section = target.querySelector('section.inline-alerts');
    expect(section).not.toBeNull();
    expect(target.querySelector('div.inline-alerts')).toBeNull();

    const labelledBy = section?.getAttribute('aria-labelledby');
    expect(labelledBy).toBeTruthy();
    const heading = labelledBy ? target.querySelector(`#${CSS.escape(labelledBy)}`) : null;
    expect(heading?.tagName).toBe('H3');
    expect(heading?.textContent?.trim()).toBe('Threshold alerts');
  });
});
