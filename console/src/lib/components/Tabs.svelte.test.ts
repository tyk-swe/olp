import { flushSync } from 'svelte';
import { beforeEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import { mountWithState } from '#test/mount.js';

const navigation = vi.hoisted(() => ({ url: new URL('http://console.test/pricing') }));

vi.mock('$app/state', () => ({
  page: {
    get url() {
      return navigation.url;
    }
  }
}));

const { default: Tabs } = await import('./Tabs.svelte');

const pricingTabs = [
  { label: 'Price lists', href: '/pricing' },
  { label: 'Discounts', href: '/pricing/discounts' },
  { label: 'Rate cards', href: '/pricing/rate-cards' },
  { label: 'Price changes', href: '/pricing/changes' }
];

function setScrollMetrics(
  node: HTMLElement,
  { clientWidth, scrollWidth, scrollLeft = 0 }: { clientWidth: number; scrollWidth: number; scrollLeft?: number }
) {
  Object.defineProperty(node, 'clientWidth', { configurable: true, value: clientWidth });
  Object.defineProperty(node, 'scrollWidth', { configurable: true, value: scrollWidth });
  Object.defineProperty(node, 'scrollLeft', { configurable: true, writable: true, value: scrollLeft });
}

class MockResizeObserver {
  static instances: MockResizeObserver[] = [];
  callback: ResizeObserverCallback;
  observed: Element[] = [];
  disconnected = false;

  constructor(callback: ResizeObserverCallback) {
    this.callback = callback;
    MockResizeObserver.instances.push(this);
  }

  observe(target: Element) {
    this.observed.push(target);
  }

  unobserve(target: Element) {
    this.observed = this.observed.filter((item) => item !== target);
  }

  disconnect() {
    this.disconnected = true;
    this.observed = [];
  }

  trigger() {
    this.callback([], this as unknown as ResizeObserver);
  }
}

beforeEach(() => {
  navigation.url = new URL('http://console.test/pricing');
  MockResizeObserver.instances = [];
});

describe('Tabs', () => {
  it('omits both scroll attributes when tabs fit within the container', () => {
    vi.stubGlobal('ResizeObserver', MockResizeObserver);
    const { target } = mountWithState(Tabs, { tabs: pricingTabs, label: 'Pricing' });
    const nav = target.querySelector('nav.tabs')!;
    const scroller = nav.querySelector<HTMLDivElement>('.tabs-scroll')!;

    setScrollMetrics(scroller, { clientWidth: 480, scrollWidth: 360, scrollLeft: 0 });
    for (const observer of MockResizeObserver.instances) observer.trigger();
    flushSync();

    expect(nav.hasAttribute('data-scroll-left')).toBe(false);
    expect(nav.hasAttribute('data-scroll-right')).toBe(false);
  });

  it('toggles data-scroll-left and data-scroll-right as scroll position and container width change', () => {
    vi.stubGlobal('ResizeObserver', MockResizeObserver);
    const { target } = mountWithState(Tabs, { tabs: pricingTabs, label: 'Pricing' });
    const nav = target.querySelector('nav.tabs')!;
    const scroller = nav.querySelector<HTMLDivElement>('.tabs-scroll')!;
    const list = nav.querySelector('ul')!;

    // Verify ResizeObserver observes both the scroll container and the tab list.
    const tabsObserver = MockResizeObserver.instances.find(
      (instance) => instance.observed.includes(scroller) && instance.observed.includes(list)
    );
    expect(tabsObserver).toBeDefined();

    // Overflowing on the right edge initially.
    setScrollMetrics(scroller, { clientWidth: 320, scrollWidth: 460, scrollLeft: 0 });
    tabsObserver!.trigger();
    flushSync();
    expect(nav.hasAttribute('data-scroll-left')).toBe(false);
    expect(nav.hasAttribute('data-scroll-right')).toBe(true);

    // Scrolled into the middle: both edges can scroll.
    scroller.scrollLeft = 60;
    scroller.dispatchEvent(new Event('scroll'));
    flushSync();
    expect(nav.hasAttribute('data-scroll-left')).toBe(true);
    expect(nav.hasAttribute('data-scroll-right')).toBe(true);

    // Scrolled to the right end: only left edge can scroll.
    scroller.scrollLeft = 140;
    scroller.dispatchEvent(new Event('scroll'));
    flushSync();
    expect(nav.hasAttribute('data-scroll-left')).toBe(true);
    expect(nav.hasAttribute('data-scroll-right')).toBe(false);

    // Container widens so all tabs fit: both attributes clear on resize.
    setScrollMetrics(scroller, { clientWidth: 500, scrollWidth: 460, scrollLeft: 0 });
    tabsObserver!.trigger();
    flushSync();
    expect(nav.hasAttribute('data-scroll-left')).toBe(false);
    expect(nav.hasAttribute('data-scroll-right')).toBe(false);
  });

  it('works without ResizeObserver and updates on scroll events', () => {
    vi.stubGlobal('ResizeObserver', undefined);
    const { target } = mountWithState(Tabs, { tabs: pricingTabs, label: 'Pricing' });
    const nav = target.querySelector('nav.tabs')!;
    const scroller = nav.querySelector<HTMLDivElement>('.tabs-scroll')!;

    setScrollMetrics(scroller, { clientWidth: 320, scrollWidth: 460, scrollLeft: 24 });
    scroller.dispatchEvent(new Event('scroll'));
    flushSync();

    expect(nav.hasAttribute('data-scroll-left')).toBe(true);
    expect(nav.hasAttribute('data-scroll-right')).toBe(true);
  });

  it('scrolls the active tab into view and preserves aria-current="page" when active changes', () => {
    const originalScrollIntoView = HTMLElement.prototype.scrollIntoView;
    const scrollIntoView = vi.fn();
    Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', {
      configurable: true,
      writable: true,
      value: scrollIntoView
    });
    onTestFinished(() => {
      if (originalScrollIntoView === undefined) {
        delete (HTMLElement.prototype as { scrollIntoView?: unknown }).scrollIntoView;
      } else {
        Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', {
          configurable: true,
          writable: true,
          value: originalScrollIntoView
        });
      }
    });

    const props = $state({ tabs: pricingTabs, label: 'Pricing', active: '/pricing' });
    const { target } = mountWithState(Tabs, props);
    const links = [...target.querySelectorAll('a')];

    expect(links[0]?.getAttribute('aria-current')).toBe('page');
    expect(links[3]?.hasAttribute('aria-current')).toBe(false);
    expect(scrollIntoView).toHaveBeenCalledTimes(1);
    expect(scrollIntoView).toHaveBeenLastCalledWith({ block: 'nearest', inline: 'nearest' });
    expect(scrollIntoView.mock.instances[0]).toBe(links[0]);

    props.active = '/pricing/changes';
    flushSync();

    expect(links[0]?.hasAttribute('aria-current')).toBe(false);
    expect(links[3]?.getAttribute('aria-current')).toBe('page');
    expect(scrollIntoView).toHaveBeenCalledTimes(2);
    expect(scrollIntoView).toHaveBeenLastCalledWith({ block: 'nearest', inline: 'nearest' });
    expect(scrollIntoView.mock.instances[1]).toBe(links[3]);
  });

  it('renders nothing when fewer than two tabs are provided', () => {
    const { target } = mountWithState(Tabs, { tabs: [pricingTabs[0]], label: 'Pricing' });
    expect(target.querySelector('nav.tabs')).toBeNull();
  });
});
