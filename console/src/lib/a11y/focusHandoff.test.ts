// @vitest-environment jsdom
import { afterEach, describe, expect, it } from 'vitest';
import { focusAfterRemoval, restoreFocusAfterUnmount } from './focusHandoff.js';

afterEach(() => {
  document.body.innerHTML = '';
});

function createButton(label: string, disabled = false): HTMLButtonElement {
  const button = document.createElement('button');
  button.type = 'button';
  button.textContent = label;
  button.disabled = disabled;
  return button;
}

describe('restoreFocusAfterUnmount', () => {
  it('moves focus to the target when focus was inside the unmounting origin', async () => {
    const origin = document.createElement('div');
    const trigger = createButton('Clear');
    origin.append(trigger);
    const target = createButton('Select all');
    document.body.append(origin, target);

    trigger.focus();
    expect(document.activeElement).toBe(trigger);

    origin.remove();
    const focused = await restoreFocusAfterUnmount(() => target, { origin });

    expect(focused).toBe(target);
    expect(document.activeElement).toBe(target);
  });

  it('moves focus when activeElement fell back to document.body', async () => {
    const target = createButton('Show checklist');
    document.body.append(target);
    document.body.focus();

    const focused = await restoreFocusAfterUnmount(target, { preventScroll: true });

    expect(focused).toBe(target);
    expect(document.activeElement).toBe(target);
  });

  it('does not steal focus when another connected control outside origin is focused', async () => {
    const origin = document.createElement('div');
    const other = createButton('Search');
    const target = createButton('Select all');
    document.body.append(origin, other, target);

    other.focus();
    const focused = await restoreFocusAfterUnmount(target, { origin });

    expect(focused).toBeNull();
    expect(document.activeElement).toBe(other);
  });

  it('skips disconnected and disabled targets to focus the next visible fallback', async () => {
    const disconnected = createButton('Detached');
    const disabled = createButton('Disabled', true);
    const fallback = createButton('Fallback');
    document.body.append(disabled, fallback);

    const focused = await restoreFocusAfterUnmount([disconnected, disabled, fallback]);

    expect(focused).toBe(fallback);
    expect(document.activeElement).toBe(fallback);
  });
});

describe('focusAfterRemoval', () => {
  it('focuses the next sibling at Math.min(index, remaining.length - 1), then falls back when empty', async () => {
    const list = document.createElement('div');
    const first = createButton('Remove 1');
    const second = createButton('Remove 2');
    const third = createButton('Remove 3');
    const fallback = createButton('Add item');
    list.append(first, second, third);
    document.body.append(list, fallback);

    first.focus();
    first.remove();
    await focusAfterRemoval({
      index: 0,
      origin: first,
      getItems: () => list.querySelectorAll('button'),
      fallback: () => fallback
    });
    expect(document.activeElement).toBe(second);

    third.focus();
    third.remove();
    await focusAfterRemoval({
      index: 1,
      origin: third,
      getItems: () => list.querySelectorAll('button'),
      fallback: () => fallback
    });
    expect(document.activeElement).toBe(second);

    second.focus();
    second.remove();
    await focusAfterRemoval({
      index: 0,
      origin: second,
      getItems: () => list.querySelectorAll('button'),
      fallback: () => fallback
    });
    expect(document.activeElement).toBe(fallback);
  });

  it('does not steal focus when focus is on an unrelated control', async () => {
    const list = document.createElement('div');
    const item = createButton('Remove 1');
    const other = createButton('Other control');
    const fallback = createButton('Add item');
    list.append(item);
    document.body.append(list, other, fallback);

    other.focus();
    item.remove();
    const focused = await focusAfterRemoval({
      index: 0,
      origin: item,
      getItems: () => list.querySelectorAll('button'),
      fallback
    });

    expect(focused).toBeNull();
    expect(document.activeElement).toBe(other);
  });
});
