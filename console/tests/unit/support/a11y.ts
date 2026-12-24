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
