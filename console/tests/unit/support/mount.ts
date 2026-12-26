import { useQueryClient, type QueryClient } from '@tanstack/svelte-query';
import { flushSync, getAllContexts, mount, unmount, type Component } from 'svelte';
import { onTestFinished } from 'vitest';
import { visibleLabel } from './a11y.js';
import StateHarness from './StateHarness.svelte';

export type MountOptions = { readonly attach?: boolean; readonly configureClient?: (client: QueryClient) => void };

export type MountedComponent = {
  readonly target: HTMLDivElement;
  readonly client: QueryClient;
  readonly unmount: () => Promise<void>;
};

export type MountedState<T> = {
  readonly value: T;
  readonly target: HTMLDivElement;
  readonly client: QueryClient;
  readonly unmount: () => Promise<void>;
};

export function mountState<T>(
  setup: (context: { target: HTMLDivElement; client: QueryClient }) => T,
  options: MountOptions = {}
): MountedState<T> {
  const target = document.createElement('div');
  if (options.attach) document.body.append(target);
  let value!: T;
  let client!: QueryClient;
  const harness = mount(StateHarness, {
    target,
    props: {
      setup: () => {
        client = useQueryClient();
        options.configureClient?.(client);
        value = setup({ target, client });
      }
    }
  });
  let disposed = false;
  const dispose = async () => {
    if (disposed) return;
    disposed = true;
    await unmount(harness);
    target.remove();
  };
  onTestFinished(dispose);
  flushSync();
  return { value, target, client, unmount: dispose };
}

export function mountWithState<Props extends Record<string, unknown>, Exports extends Record<string, unknown>>(
  component: Component<Props, Exports>,
  ...args: Record<string, never> extends Props
    ? [props?: NoInfer<Props>, options?: MountOptions]
    : [props: NoInfer<Props>, options?: MountOptions]
): MountedComponent {
  const [props, options = {}] = args;
  const target = document.createElement('div');
  if (options.attach) document.body.append(target);
  let child!: Exports;
  let client!: QueryClient;
  const harness = mount(StateHarness, {
    target,
    props: {
      setup: () => {
        client = useQueryClient();
        options.configureClient?.(client);
        child = mount(component, { target, props: (props ?? {}) as Props, context: getAllContexts() });
      }
    }
  });
  let disposed = false;
  const dispose = async () => {
    if (disposed) return;
    disposed = true;
    await unmount(child);
    await unmount(harness);
    target.remove();
  };
  onTestFinished(dispose);
  flushSync();
  return { target, client, unmount: dispose };
}

export function findButton(target: ParentNode, label: string): HTMLButtonElement | undefined {
  const buttons = [...target.querySelectorAll('button')];
  return (
    buttons.find((item) => item.textContent?.replace(/\s+/g, ' ').trim() === label) ??
    buttons.find((item) => visibleLabel(item) === label)
  );
}

export function clickButton(target: ParentNode, label: string): void {
  const button = findButton(target, label);
  if (!button) throw new Error(`Missing button ${label}`);
  button.click();
  flushSync();
}

export function setFieldValue(
  element: HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement,
  value: string,
  event: 'input' | 'change' = element instanceof HTMLSelectElement ? 'change' : 'input'
): void {
  element.value = value;
  element.dispatchEvent(new Event(event, { bubbles: true }));
  flushSync();
}

export function labelText(node: Node): string {
  if (node.nodeType === Node.TEXT_NODE) return node.textContent ?? '';
  if (node.nodeType !== Node.ELEMENT_NODE) return '';
  const el = node as Element;
  if (el.getAttribute('aria-hidden') === 'true') return '';
  return [...el.childNodes].map(labelText).join('').trim();
}

export function findControl(target: ParentNode, label: string): HTMLInputElement;
export function findControl<T extends Element>(target: ParentNode, label: string, kind: abstract new () => T): T;
export function findControl(target: ParentNode, label: string, kind: abstract new () => Element = HTMLInputElement) {
  const control = [...target.querySelectorAll('label')].find((item) => labelText(item) === label)?.control;
  if (!(control instanceof kind)) throw new Error(`Missing ${kind.name} ${label}`);
  return control;
}

export function reportedError(control: Element): string | undefined {
  if (control.getAttribute('aria-invalid') !== 'true') return undefined;
  const [id] = (control.getAttribute('aria-describedby') ?? '').split(' ');
  return control.ownerDocument.getElementById(id)?.textContent?.trim();
}

export function submitForm(target: ParentNode): void {
  target.querySelector('form')?.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
  flushSync();
}
