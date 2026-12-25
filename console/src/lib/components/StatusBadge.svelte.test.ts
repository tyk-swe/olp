import { createRawSnippet, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished } from 'vitest';
import StatusBadge from './StatusBadge.svelte';

function mountBadge(props: Parameters<typeof StatusBadge>[1]) {
  const target = document.createElement('div');
  const component = mount(StatusBadge, { target, props });
  onTestFinished(() => unmount(component));
  return target;
}

describe('StatusBadge', () => {
  it('renders label without sr-only text when srLabel is omitted', () => {
    const target = mountBadge({ label: 'Complete', tone: 'success' });
    const badge = target.querySelector('.badge');
    expect(badge).not.toBeNull();
    expect(badge?.classList.contains('success')).toBe(true);
    expect(badge?.textContent?.trim()).toBe('Complete');
    expect(badge?.querySelector('.sr-only')).toBeNull();
  });

  it('renders srLabel inside .sr-only alongside the visible label', () => {
    const target = mountBadge({ label: '3', tone: 'warning', srLabel: 'uncharged attempts' });
    const badge = target.querySelector('.badge');
    const srOnly = badge?.querySelector('.sr-only');
    expect(srOnly).not.toBeNull();
    expect(srOnly?.textContent?.trim()).toBe('uncharged attempts');
    expect(badge?.textContent?.replace(/\s+/g, ' ').trim()).toBe('3 uncharged attempts');
  });

  it('renders srLabel alongside custom children snippet', () => {
    const children = createRawSnippet(() => ({ render: () => '<strong>99%</strong>' }));
    const target = mountBadge({ tone: 'success', srLabel: 'cache hit rate', children });
    const badge = target.querySelector('.badge');
    expect(badge?.querySelector('strong')?.textContent).toBe('99%');
    expect(badge?.querySelector('.sr-only')?.textContent?.trim()).toBe('cache hit rate');
  });
});
