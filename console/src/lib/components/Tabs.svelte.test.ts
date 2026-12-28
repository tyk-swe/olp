import { flushSync, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { mountWithState } from '#test/mount.js';
import type { TabLink } from './tabLinks.js';

const { pageState } = vi.hoisted(() => ({ pageState: { url: new URL('http://console.test/pricing') } }));

vi.mock('$app/state', () => ({ page: pageState }));

import Tabs from './Tabs.svelte';

const pricingTabs: readonly TabLink[] = [
  { href: '/pricing', label: 'Price lists' },
  { href: '/pricing/discounts', label: 'Discounts' },
  { href: '/pricing/rate-cards', label: 'Rate cards' },
  { href: '/pricing/changes', label: 'Price changes' }
];

function setScrollGeometry(
  el: HTMLElement,
  geometry: { clientWidth: number; scrollWidth: number; scrollLeft?: number }
): void {
  Object.defineProperty(el, 'clientWidth', { configurable: true, value: geometry.clientWidth });
  Object.defineProperty(el, 'scrollWidth', { configurable: true, value: geometry.scrollWidth });
  if (geometry.scrollLeft !== undefined) {
    Object.defineProperty(el, 'scrollLeft', { configurable: true, writable: true, value: geometry.scrollLeft });
  }
}

class FakeResizeObserver {
  static callbacks: ResizeObserverCallback[] = [];
  static observed: Element[] = [];
  static disconnected = 0;

  constructor(cb: ResizeObserverCallback) {
    FakeResizeObserver.callbacks.push(cb);
  }
  observe(el: Element) {
    FakeResizeObserver.observed.push(el);
  }
  unobserve() {}
  disconnect() {
    FakeResizeObserver.disconnected += 1;
  }
}

describe('Tabs', () => {
  it('omits scroll attributes when all tabs fit without overflow', () => {
    pageState.url = new URL('http://console.test/pricing');
    const { target } = mountWithState(Tabs, { tabs: pricingTabs, label: 'Pricing' }, { attach: true });

    const nav = target.querySelector<HTMLElement>('nav.tabs')!;
    const scroller = nav.querySelector<HTMLDivElement>('.tabs-scroll')!;
    setScrollGeometry(scroller, { clientWidth: 600, scrollWidth: 420, scrollLeft: 0 });
    scroller.dispatchEvent(new Event('scroll'));
    flushSync();

    expect(nav.hasAttribute('data-scroll-left')).toBe(false);
    expect(nav.hasAttribute('data-scroll-right')).toBe(false);
  });

  it('toggles data-scroll-left and data-scroll-right as scroll position and container width change', async () => {
    FakeResizeObserver.callbacks = [];
    FakeResizeObserver.observed = [];
    FakeResizeObserver.disconnected = 0;

    vi.stubGlobal('ResizeObserver', FakeResizeObserver);
    pageState.url = new URL('http://console.test/pricing');

    const { target, unmount: dispose } = mountWithState(
      Tabs,
      { tabs: pricingTabs, label: 'Pricing' },
      { attach: true }
    );
    const nav = target.querySelector<HTMLElement>('nav.tabs')!;
    const scroller = nav.querySelector<HTMLDivElement>('.tabs-scroll')!;
    const list = nav.querySelector<HTMLUListElement>('ul')!;

    expect(FakeResizeObserver.observed).toContain(scroller);
    expect(FakeResizeObserver.observed).toContain(list);

    // Overflowing at the left edge: right fade only
    setScrollGeometry(scroller, { clientWidth: 358, scrollWidth: 480, scrollLeft: 0 });
    FakeResizeObserver.callbacks.forEach((cb) => cb([], {} as ResizeObserver));
    flushSync();
    expect(nav.hasAttribute('data-scroll-left')).toBe(false);
    expect(nav.hasAttribute('data-scroll-right')).toBe(true);

    // Scrolled into the middle: both left and right fades
    scroller.scrollLeft = 60;
    scroller.dispatchEvent(new Event('scroll'));
    flushSync();
    expect(nav.hasAttribute('data-scroll-left')).toBe(true);
    expect(nav.hasAttribute('data-scroll-right')).toBe(true);

    // Scrolled to the right edge: left fade only
    scroller.scrollLeft = 122;
    scroller.dispatchEvent(new Event('scroll'));
    flushSync();
    expect(nav.hasAttribute('data-scroll-left')).toBe(true);
    expect(nav.hasAttribute('data-scroll-right')).toBe(false);

    // Resized to desktop width where all tabs fit: neither fade
    setScrollGeometry(scroller, { clientWidth: 700, scrollWidth: 480, scrollLeft: 0 });
    FakeResizeObserver.callbacks.forEach((cb) => cb([], {} as ResizeObserver));
    flushSync();
    expect(nav.hasAttribute('data-scroll-left')).toBe(false);
    expect(nav.hasAttribute('data-scroll-right')).toBe(false);

    await dispose();
    expect(FakeResizeObserver.disconnected).toBeGreaterThan(0);
  });

  it('works without ResizeObserver', () => {
    vi.stubGlobal('ResizeObserver', undefined);
    pageState.url = new URL('http://console.test/pricing');

    const { target } = mountWithState(Tabs, { tabs: pricingTabs, label: 'Pricing' }, { attach: true });
    const nav = target.querySelector<HTMLElement>('nav.tabs')!;
    const scroller = nav.querySelector<HTMLDivElement>('.tabs-scroll')!;

    setScrollGeometry(scroller, { clientWidth: 358, scrollWidth: 480, scrollLeft: 0 });
    scroller.dispatchEvent(new Event('scroll'));
    flushSync();

    expect(nav.hasAttribute('data-scroll-left')).toBe(false);
    expect(nav.hasAttribute('data-scroll-right')).toBe(true);
  });

  it('preserves aria-current="page" and scrolls the active tab into view on mount and active change', async () => {
    const scrollIntoView = vi.fn();
    Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', {
      configurable: true,
      writable: true,
      value: scrollIntoView
    });
    onTestFinished(() => {
      delete (HTMLElement.prototype as { scrollIntoView?: unknown }).scrollIntoView;
    });

    const target = document.createElement('div');
    document.body.append(target);
    const props = $state({ tabs: pricingTabs, label: 'Pricing', active: '/pricing/changes' });
    const instance = mount(Tabs, { target, props });
    onTestFinished(async () => {
      await unmount(instance);
      target.remove();
    });
    flushSync();

    const links = [...target.querySelectorAll<HTMLAnchorElement>('a')];
    expect(links.map((a) => a.getAttribute('aria-current'))).toEqual([null, null, null, 'page']);
    expect(scrollIntoView).toHaveBeenCalledWith({ block: 'nearest', inline: 'nearest' });
    expect(scrollIntoView.mock.instances.at(-1)).toBe(links[3]);

    scrollIntoView.mockClear();
    props.active = '/pricing/discounts';
    flushSync();

    expect(links.map((a) => a.getAttribute('aria-current'))).toEqual([null, 'page', null, null]);
    expect(scrollIntoView).toHaveBeenCalledWith({ block: 'nearest', inline: 'nearest' });
    expect(scrollIntoView.mock.instances.at(-1)).toBe(links[1]);
  });
});
