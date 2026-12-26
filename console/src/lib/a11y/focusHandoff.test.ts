// @vitest-environment jsdom
import { tick } from 'svelte';
import { afterEach, describe, expect, it } from 'vitest';
import { focusAfterRemoval, handoffFocusOnUnmount, restoreFocusAfterUnmount } from './focusHandoff.js';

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

  it('falls back when the only remaining sibling button becomes disabled', async () => {
    const list = document.createElement('div');
    const first = createButton('Remove 1');
    const second = createButton('Remove 2');
    const fallback = createButton('Add mapping');
    fallback.setAttribute('data-add-mapping', '');
    list.append(first, second, fallback);
    document.body.append(list);

    second.focus();
    second.remove();
    first.disabled = true;

    const focused = await focusAfterRemoval({
      index: 1,
      origin: second,
      container: list,
      getItems: () => list.querySelectorAll('button:not([data-add-mapping])'),
      fallback: '[data-add-mapping]'
    });

    expect(focused).toBe(fallback);
    expect(document.activeElement).toBe(fallback);
  });

  it('aborts when the container disconnects before tick completes (whole-view teardown)', async () => {
    const view = document.createElement('section');
    const item = createButton('Remove');
    const external = createButton('External fallback');
    view.append(item);
    document.body.append(view, external);

    item.focus();
    const pending = focusAfterRemoval({
      index: 0,
      origin: item,
      container: view,
      getItems: () => view.querySelectorAll('button'),
      fallback: external
    });
    view.remove();

    const focused = await pending;
    expect(focused).toBeNull();
    expect(document.activeElement).not.toBe(external);
  });
});

describe('handoffFocusOnUnmount', () => {
  it('moves focus to a CSS selector fallback inside the container when the action node unmounts', async () => {
    const section = document.createElement('section');
    const input = document.createElement('input');
    input.id = 'setting-input';
    const actions = document.createElement('div');
    const reset = createButton('Reset');
    actions.append(reset);
    section.append(input, actions);
    document.body.append(section);

    const action = handoffFocusOnUnmount(actions, { container: section, target: '#setting-input' });

    reset.focus();
    expect(document.activeElement).toBe(reset);

    actions.remove();
    action.destroy?.();
    await tick();

    expect(document.activeElement).toBe(input);
  });

  it('hands off focus to the next enabled list sibling or fallback when an item unmounts', async () => {
    const container = document.createElement('div');
    const row1 = document.createElement('div');
    const remove1 = createButton('Remove 1');
    remove1.setAttribute('data-remove', '');
    row1.append(remove1);

    const row2 = document.createElement('div');
    const remove2 = createButton('Remove 2');
    remove2.setAttribute('data-remove', '');
    row2.append(remove2);

    const add = createButton('Add');
    add.setAttribute('data-add', '');
    container.append(row1, row2, add);
    document.body.append(container);

    const action1 = handoffFocusOnUnmount(row1, {
      container,
      items: '[data-remove]',
      index: 0,
      fallback: '[data-add]'
    });
    const action2 = handoffFocusOnUnmount(row2, {
      container,
      items: '[data-remove]',
      index: 1,
      fallback: '[data-add]'
    });

    remove1.focus();
    row1.remove();
    action1.destroy?.();
    await tick();
    expect(document.activeElement).toBe(remove2);

    action2.update?.({ container, items: '[data-remove]', index: 0, fallback: '[data-add]' });
    remove2.focus();
    row2.remove();
    action2.destroy?.();
    await tick();
    expect(document.activeElement).toBe(add);
  });

  it('does not steal focus if the user moved focus elsewhere before an async unmount completes', async () => {
    const section = document.createElement('section');
    const input = document.createElement('input');
    const otherInput = document.createElement('input');
    const actions = document.createElement('div');
    const save = createButton('Save');
    actions.append(save);
    section.append(input, otherInput, actions);
    document.body.append(section);

    const action = handoffFocusOnUnmount(actions, { container: section, target: input });

    save.focus();
    await Promise.resolve();
    otherInput.focus();

    actions.remove();
    action.destroy?.();
    await tick();

    expect(document.activeElement).toBe(otherInput);
  });

  it('guards destroy against whole-view teardown when the container disconnects', async () => {
    const dialog = document.createElement('div');
    const actions = document.createElement('div');
    const cancel = createButton('Cancel');
    const pageControl = createButton('Page control');
    actions.append(cancel);
    dialog.append(actions);
    document.body.append(dialog, pageControl);

    const action = handoffFocusOnUnmount(actions, { target: pageControl });

    cancel.focus();
    dialog.remove();
    action.destroy?.();
    await tick();

    expect(document.activeElement).not.toBe(pageControl);
  });
});
