import { describe, expect, it, vi } from 'vitest';
import { formatDate, localTimeZoneName } from '#lib/format.js';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue } from '#test/mount.js';
import RuleSilenceEditor from './RuleSilenceEditor.svelte';
import { makeRule } from './test/fixtures';

describe('RuleSilenceEditor', () => {
  it('parses Start and End as local time and submits RFC 3339 instants', async () => {
    const bodies: unknown[] = [];
    const saved = vi.fn(async () => {});
    const rule = makeRule({ silence: null });

    serve(
      routes({
        'PATCH /api/v1/notifications/rules/rule-id': async (request) => {
          const body = await request.json();
          bodies.push(body);
          return json({ ...rule, silence: body.silence });
        }
      }),
      ['read', 'settings']
    );

    const { target } = mountWithState(RuleSilenceEditor, { rule, disabled: false, saved }, { attach: true });

    const startInput = findControl(target, 'Start', HTMLInputElement);
    const endInput = findControl(target, 'End', HTMLInputElement);
    expect(target.textContent).not.toContain('Start (UTC)');
    expect(target.textContent).not.toContain('End (UTC)');

    const startLocal = '2026-07-15T14:00';
    const endLocal = '2026-07-15T16:00';
    setFieldValue(startInput, startLocal);
    setFieldValue(endInput, endLocal);

    const startHint = target.querySelector<HTMLElement>(`#${CSS.escape(`${startInput.id}-hint`)}`);
    expect(startHint?.textContent).toBe(`Local time (${localTimeZoneName(new Date(startLocal))}).`);

    findButton(target, 'Schedule silence')?.click();

    await eventually(() => expect(saved).toHaveBeenCalledTimes(1));
    expect(bodies).toEqual([
      { silence: { starts_at: new Date(startLocal).toISOString(), ends_at: new Date(endLocal).toISOString() } }
    ]);
  });

  it('renders scheduled silence boundaries using formatDate with a timezone abbreviation', () => {
    const startsAt = '2099-07-15T21:00:00Z';
    const endsAt = '2099-07-15T23:00:00Z';
    const rule = makeRule({ silence: { starts_at: startsAt, ends_at: endsAt } });

    const { target } = mountWithState(RuleSilenceEditor, { rule, disabled: false, saved: async () => {} });

    const times = [...target.querySelectorAll('time')];
    expect(times).toHaveLength(2);
    expect(times[0]?.textContent?.trim()).toBe(formatDate(startsAt));
    expect(times[1]?.textContent?.trim()).toBe(formatDate(endsAt));
  });

  it('validates that end time is after start time', async () => {
    const rule = makeRule({ silence: null });
    const { target } = mountWithState(
      RuleSilenceEditor,
      { rule, disabled: false, saved: async () => {} },
      { attach: true }
    );

    const startInput = findControl(target, 'Start', HTMLInputElement);
    const endInput = findControl(target, 'End', HTMLInputElement);
    setFieldValue(startInput, '2026-07-15T16:00');
    setFieldValue(endInput, '2026-07-15T14:00');

    findButton(target, 'Schedule silence')?.click();
    await eventually(() => expect(reportedError(endInput)).toBe('Enter an end time after the start time.'));
  });
});
