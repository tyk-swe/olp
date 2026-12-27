import { expect } from 'vitest';

function normalizeText(value: string): string {
  return value.replace(/\s+/g, ' ').trim();
}

function visibleTextFromNode(node: Node): string {
  if (node.nodeType === Node.TEXT_NODE) return node.textContent ?? '';
  if (node.nodeType !== Node.ELEMENT_NODE) return '';
  const el = node as Element;
  if (el.getAttribute('aria-hidden') === 'true' || el.classList.contains('sr-only')) return '';
  return [...el.childNodes].map(visibleTextFromNode).join(' ');
}

function associatedLabelText(element: Element): string {
  if (
    element instanceof HTMLInputElement ||
    element instanceof HTMLSelectElement ||
    element instanceof HTMLTextAreaElement
  ) {
    const labels = element.labels ? [...element.labels] : [];
    return normalizeText(labels.map((label) => visibleTextFromNode(label)).join(' '));
  }
  return '';
}

export function visibleLabel(element: Element): string {
  if (
    element instanceof HTMLInputElement ||
    element instanceof HTMLSelectElement ||
    element instanceof HTMLTextAreaElement
  ) {
    return associatedLabelText(element);
  }
  return normalizeText(visibleTextFromNode(element));
}

export function accessibleName(element: Element): string {
  const labelledBy = element.getAttribute('aria-labelledby');
  if (labelledBy) {
    const resolved = labelledBy
      .split(/\s+/)
      .map((id) => element.ownerDocument.getElementById(id)?.textContent ?? '')
      .join(' ');
    const normalized = normalizeText(resolved);
    if (normalized) return normalized;
  }

  const ariaLabel = element.getAttribute('aria-label');
  if (ariaLabel !== null) return normalizeText(ariaLabel);

  if (
    element instanceof HTMLInputElement ||
    element instanceof HTMLSelectElement ||
    element instanceof HTMLTextAreaElement
  ) {
    return associatedLabelText(element);
  }

  return normalizeText(element.textContent ?? '');
}

/**
 * Checks WCAG 2.2 SC 2.5.3 (Label in Name) / axe-core `label-content-name-mismatch`:
 * every interactive control with a visible label must include that label in its accessible name.
 */
export function labelContentNameMismatches(root: ParentNode): string[] {
  const violations: string[] = [];
  const controls = root.querySelectorAll('a[href], button, input:not([type="hidden"]), select, textarea');
  for (const control of controls) {
    const visible = visibleLabel(control);
    if (!visible) continue;
    const name = accessibleName(control);
    if (!name.toLowerCase().includes(visible.toLowerCase())) {
      violations.push(
        `<${control.tagName.toLowerCase()}> visible label ${JSON.stringify(visible)} not in accessible name ${JSON.stringify(name)}`
      );
    }
  }
  return violations;
}

/**
 * Asserts that every repeated action button/link has a non-empty accessible name,
 * preserves its visible label inside its accessible name (WCAG 2.2 SC 2.5.3),
 * and produces distinct accessible names across all controls (WCAG 2.2 SC 2.4.6).
 */
export function assertUniqueActionNames(controls: Iterable<Element>): string[] {
  const list = [...controls];
  expect(list.length).toBeGreaterThan(0);
  const names: string[] = [];
  for (const control of list) {
    const name = accessibleName(control);
    expect(name).not.toBe('');
    const visible = visibleLabel(control);
    if (visible) {
      expect(name.toLowerCase()).toContain(visible.toLowerCase());
    }
    names.push(name);
  }
  expect(new Set(names).size).toBe(names.length);
  return names;
}

/**
 * Asserts WCAG 2.2 SC 3.3.1 / SC 1.3.1 error linkage on an invalid form control:
 * `aria-invalid="true"`, a non-empty `aria-describedby`, and a resolved error element
 * in the document matching `expectedMessage` when provided.
 */
export function assertInvalidFieldLinkage(control: Element, expectedMessage?: string | RegExp): HTMLElement {
  expect(control.getAttribute('aria-invalid')).toBe('true');
  const describedBy = control.getAttribute('aria-describedby')?.trim() ?? '';
  expect(describedBy).not.toBe('');
  const ids = describedBy.split(/\s+/).filter(Boolean);
  const elements = ids
    .map((id) => control.ownerDocument.getElementById(id))
    .filter((el): el is HTMLElement => el !== null);
  expect(elements.length).toBeGreaterThan(0);

  const errorEl =
    elements.find((el) => el.getAttribute('role') === 'alert') ??
    (expectedMessage
      ? elements.find((el) =>
          typeof expectedMessage === 'string'
            ? (el.textContent ?? '').includes(expectedMessage)
            : expectedMessage.test(el.textContent ?? '')
        )
      : elements[0]);

  expect(errorEl).toBeDefined();
  if (expectedMessage) {
    if (typeof expectedMessage === 'string') {
      expect(errorEl!.textContent).toContain(expectedMessage);
    } else {
      expect(errorEl!.textContent).toMatch(expectedMessage);
    }
  }
  return errorEl!;
}
