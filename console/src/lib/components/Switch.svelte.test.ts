import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { findControl, mountWithState } from '#test/mount.js';
import InputField from './InputField.svelte';
import SegmentedRadioGroup from './SegmentedRadioGroup.svelte';
import Switch from './Switch.svelte';

describe('Switch', () => {
  it('toggles via role="switch" and suppresses clicks when disabled', () => {
    const onChange = vi.fn();
    const { target } = mountWithState(Switch, { checked: false, 'aria-label': 'Auto-publish', onChange });

    const toggle = target.querySelector('[role="switch"]') as HTMLButtonElement;
    expect(toggle).not.toBeNull();
    expect(toggle.type).toBe('button');
    expect(toggle.getAttribute('aria-checked')).toBe('false');
    toggle.click();
    flushSync();
    expect(onChange).toHaveBeenCalledExactlyOnceWith(true);

    const disabledOnChange = vi.fn();
    const disabledMount = mountWithState(Switch, {
      checked: true,
      disabled: true,
      'aria-label': 'Locked',
      onChange: disabledOnChange
    });
    const disabledToggle = disabledMount.target.querySelector('[role="switch"]') as HTMLButtonElement;
    expect(disabledToggle.disabled).toBe(true);
    expect(disabledToggle.getAttribute('aria-checked')).toBe('true');
    disabledToggle.click();
    flushSync();
    expect(disabledOnChange).not.toHaveBeenCalled();
  });
});

describe('SegmentedRadioGroup disabled prop', () => {
  it('disables all radio inputs when disabled is true', () => {
    const onChange = vi.fn();
    const { target } = mountWithState(SegmentedRadioGroup, {
      label: 'Import format',
      name: 'format',
      value: 'json',
      items: [
        { value: 'json', label: 'Native JSON' },
        { value: 'litellm', label: 'LiteLLM config.yaml' }
      ],
      hideLabel: true,
      disabled: true,
      onChange
    });

    const radios = [...target.querySelectorAll('input[type="radio"]')] as HTMLInputElement[];
    expect(radios).toHaveLength(2);
    expect(radios.every((radio) => radio.disabled)).toBe(true);
    radios[1].click();
    flushSync();
    expect(onChange).not.toHaveBeenCalled();
  });
});

describe('InputField id forwarding', () => {
  it('forwards explicit id to FormField label and input', () => {
    const { target } = mountWithState(InputField, {
      id: 'secret-openai/primary',
      label: 'Credential openai/primary',
      type: 'password',
      value: ''
    });

    const input = findControl(target, 'Credential openai/primary', HTMLInputElement);
    expect(input.id).toBe('secret-openai/primary');
    expect(target.querySelector('label')?.getAttribute('for')).toBe('secret-openai/primary');
  });
});
