import { expect, it, vi } from 'vitest';
import { accessibleName, labelContentNameMismatches, visibleLabel } from '#test/a11y.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import SinkTestAction, { type TestDeliveryResult } from './SinkTestAction.svelte';

it('exposes the sink name in the trigger button accessible name while preserving the visible label', () => {
  const { target } = mountWithState(SinkTestAction, {
    sinkName: 'production-events',
    runTest: vi.fn(async () => ({ status: 'delivered' as const, duration_ms: 15 }))
  });

  const trigger = target.querySelector('button')!;
  expect(visibleLabel(trigger)).toBe('Send test');
  expect(accessibleName(trigger)).toBe('Send test to production-events');
  expect(labelContentNameMismatches(target)).toEqual([]);
});

it('renders inline status without opening a dialog and cancels in-flight requests cleanly', async () => {
  let receivedSignal: AbortSignal | undefined;
  const pending = Promise.withResolvers<TestDeliveryResult>();
  const { target } = mountWithState(SinkTestAction, {
    sinkName: 'production-events',
    label: 'Test saved sink',
    presentation: 'inline',
    note: 'Tests the last saved sink configuration, not unsaved edits.',
    runTest: (signal) => {
      receivedSignal = signal;
      signal.addEventListener('abort', () => pending.reject(new DOMException('Aborted', 'AbortError')));
      return pending.promise;
    }
  });

  clickButton(target, 'Test saved sink');
  await eventually(() => expect(findButton(target, 'Cancel test')).toBeDefined());
  expect(target.querySelector('dialog')).toBeNull();
  expect(target.querySelector('[role="status"]')?.textContent).toContain('Sending test event');
  expect(target.textContent).toContain('Tests the last saved sink configuration, not unsaved edits.');
  expect(receivedSignal?.aborted).toBe(false);

  clickButton(target, 'Cancel test');
  await eventually(() => expect(target.querySelector('[role="status"]')?.textContent).toContain('Canceled'));
  expect(receivedSignal?.aborted).toBe(true);
  expect(target.querySelector('.callout')).toBeNull();
  expect(findButton(target, 'Test saved sink')?.disabled).toBe(false);

  clickButton(target, 'Dismiss');
  await eventually(() => expect(target.querySelector('[role="status"]')).toBeNull());
});

it('aborts an in-flight test when the modal dialog is dismissed or the component unmounts', async () => {
  const signals: AbortSignal[] = [];
  const { target } = mountWithState(SinkTestAction, {
    sinkName: 'production-events',
    runTest: (signal) => {
      signals.push(signal);
      return new Promise<TestDeliveryResult>((_, reject) => {
        signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')));
      });
    }
  });

  clickButton(target, 'Send test');
  await eventually(() => expect(target.querySelector('dialog')).not.toBeNull());
  expect(findButton(target, 'Close')?.disabled).toBe(false);
  expect(findButton(target, 'Cancel test')).toBeDefined();

  clickButton(target, 'Close');
  await eventually(() => expect(target.querySelector('dialog')).toBeNull());
  expect(signals[0]?.aborted).toBe(true);
  expect(findButton(target, 'Send test')?.disabled).toBe(false);

  const inlineMount = mountWithState(SinkTestAction, {
    sinkName: 'inline-sink',
    presentation: 'inline',
    runTest: (signal) => {
      signals.push(signal);
      return new Promise<TestDeliveryResult>(() => {});
    }
  });
  clickButton(inlineMount.target, 'Send test');
  await eventually(() => expect(signals).toHaveLength(2));
  expect(signals[1]?.aborted).toBe(false);
  inlineMount.unmount();
  expect(signals[1]?.aborted).toBe(true);
});

it.each([
  ['endpoint', 'Destination URL was rejected', 'egress policy'],
  ['credential', 'Sink credentials are invalid or incomplete', 'signing secret'],
  ['timeout', 'Destination timed out', '15 seconds'],
  ['network', 'Could not reach the destination', 'DNS resolution'],
  ['status', 'Destination returned an error response', 'non-2xx HTTP status'],
  ['otlp_response', 'OTLP endpoint returned an unreadable response', 'protobuf response'],
  ['otlp_rejected', 'OTLP collector rejected the test event', 'collector schema'],
  ['authentication', 'Cloud storage authentication failed', 'workload identity'],
  ['unmapped', 'Test event could not be formatted for this sink', 'project mappings'],
  ['some_future_error_code', 'Test delivery failed', 'try again'],
  [undefined, 'Test delivery failed', 'try again']
] as const)(
  'renders plain-language guidance for error code %s without printing raw snake_case codes',
  async (errorCode, expectedTitle, expectedGuidance) => {
    const { target } = mountWithState(SinkTestAction, {
      sinkName: 'production-events',
      presentation: 'inline',
      runTest: async () => ({ status: 'failed' as const, duration_ms: 88, error_code: errorCode })
    });

    clickButton(target, 'Send test');
    await eventually(() => expect(target.querySelector('[role="status"]')?.textContent).toContain(expectedTitle));
    const statusText = target.querySelector('[role="status"]')?.textContent ?? '';
    expect(statusText).toContain(expectedGuidance);
    expect(statusText).toContain('88 ms');
    expect(statusText).not.toContain('Error code');
    if (errorCode && errorCode.includes('_')) {
      expect(statusText).not.toContain(errorCode);
    }
  }
);

it('moves focus from Cancel test to Dismiss and restores focus to the trigger when the inline panel closes', async () => {
  const pending = Promise.withResolvers<TestDeliveryResult>();
  const { target } = mountWithState(
    SinkTestAction,
    {
      sinkName: 'production-events',
      label: 'Test saved sink',
      presentation: 'inline',
      runTest: (signal) => {
        signal.addEventListener('abort', () => pending.reject(new DOMException('Aborted', 'AbortError')));
        return pending.promise;
      }
    },
    { attach: true }
  );

  const trigger = findButton(target, 'Test saved sink')!;
  trigger.focus();
  trigger.click();
  await eventually(() => expect(findButton(target, 'Cancel test')).toBeDefined());

  const cancelBtn = findButton(target, 'Cancel test')!;
  cancelBtn.focus();
  cancelBtn.click();

  await eventually(() => {
    const dismissBtn = findButton(target, 'Dismiss');
    expect(dismissBtn).toBeDefined();
    expect(document.activeElement).toBe(dismissBtn);
  });

  const dismissBtn = findButton(target, 'Dismiss')!;
  dismissBtn.click();

  await eventually(() => {
    expect(target.querySelector('.inline-test-panel')).toBeNull();
    expect(document.activeElement).toBe(trigger);
  });
});

it('does not steal focus when the inline panel closes while focus is on an unrelated control', async () => {
  const { target } = mountWithState(
    SinkTestAction,
    {
      sinkName: 'production-events',
      presentation: 'inline',
      runTest: async () => ({ status: 'delivered' as const, duration_ms: 12 })
    },
    { attach: true }
  );

  const externalButton = document.createElement('button');
  externalButton.textContent = 'Unrelated';
  target.appendChild(externalButton);

  clickButton(target, 'Send test');
  await eventually(() => expect(findButton(target, 'Dismiss')).toBeDefined());

  externalButton.focus();
  expect(document.activeElement).toBe(externalButton);

  clickButton(target, 'Dismiss');
  await eventually(() => expect(target.querySelector('.inline-test-panel')).toBeNull());
  expect(document.activeElement).toBe(externalButton);
});
