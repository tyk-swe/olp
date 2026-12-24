import { afterEach, describe, expect, it } from 'vitest';
import { focusFormError } from './focusError';

function mount(html: string) {
  const host = document.createElement('div');
  host.innerHTML = html;
  document.body.append(host);
  return host;
}

describe('focusFormError', () => {
  afterEach(() => {
    document.body.innerHTML = '';
  });

  it('ignores null and undefined roots without moving focus', async () => {
    const host = mount('<button id="existing">Keep focus</button>');
    const existing = host.querySelector<HTMLButtonElement>('#existing')!;
    existing.focus();

    await focusFormError(null);
    expect(document.activeElement).toBe(existing);

    await focusFormError(undefined);
    expect(document.activeElement).toBe(existing);
  });

  it('does not focus elements inside a disconnected root', async () => {
    const host = mount('<button id="existing">Keep focus</button>');
    const existing = host.querySelector<HTMLButtonElement>('#existing')!;
    existing.focus();

    const detached = document.createElement('form');
    detached.innerHTML = '<input id="bad" aria-invalid="true" />';

    await focusFormError(detached);
    expect(document.activeElement).toBe(existing);
  });

  it('does not focus when the root disconnects while awaiting tick', async () => {
    const host = mount('<button id="existing">Keep focus</button><form><input id="bad" aria-invalid="true" /></form>');
    const existing = host.querySelector<HTMLButtonElement>('#existing')!;
    const form = host.querySelector('form')!;
    existing.focus();

    const pending = focusFormError(form);
    form.remove();
    await pending;

    expect(document.activeElement).toBe(existing);
  });

  it('focuses the first enabled invalid control and skips disabled ones', async () => {
    const host = mount(`
      <form>
        <div data-error-summary tabindex="-1">Fix errors</div>
        <input id="disabled-invalid" aria-invalid="true" disabled />
        <input id="first-invalid" aria-invalid="true" />
        <input id="second-invalid" aria-invalid="true" />
      </form>
    `);

    await focusFormError(host.querySelector('form'));

    expect(document.activeElement).toBe(host.querySelector('#first-invalid'));
  });

  it('falls back to the error summary when no enabled invalid control exists', async () => {
    const host = mount(`
      <form>
        <div id="summary" data-error-summary tabindex="-1">Request failed</div>
        <input aria-invalid="true" disabled />
      </form>
    `);

    await focusFormError(host.querySelector('form'));

    expect(document.activeElement).toBe(host.querySelector('#summary'));
  });

  it('opens a collapsed details container before focusing the error target', async () => {
    const host = mount(`
      <form>
        <details id="advanced">
          <summary>Advanced</summary>
          <input id="nested-invalid" aria-invalid="true" />
        </details>
      </form>
    `);
    const details = host.querySelector<HTMLDetailsElement>('#advanced')!;
    expect(details.open).toBe(false);

    await focusFormError(host.querySelector('form'));

    expect(details.open).toBe(true);
    expect(document.activeElement).toBe(host.querySelector('#nested-invalid'));
  });
});
