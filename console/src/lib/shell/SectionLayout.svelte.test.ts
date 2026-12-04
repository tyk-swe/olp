import { createRawSnippet } from 'svelte';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';

const navigation = vi.hoisted(() => ({
  url: new URL('http://console.test/members/people'),
  goto: vi.fn(async () => {})
}));

vi.mock('$app/state', () => ({
  page: {
    get url() {
      return navigation.url;
    }
  }
}));

vi.mock('$app/navigation', () => ({
  goto: navigation.goto
}));

const { default: SectionLayout } = await import('./SectionLayout.svelte');

const body = createRawSnippet(() => ({
  render: () => '<p data-testid="section-body">Section content</p>'
}));

beforeEach(() => {
  navigation.goto.mockClear();
});

describe('SectionLayout', () => {
  it('shows an unauthorized notice instead of blank content on a forbidden tab URL', async () => {
    navigation.url = new URL('http://console.test/members/people');
    serve(() => json({}), ['read', 'usage', 'self']);
    const { target } = mountWithState(SectionLayout, { children: body });

    await eventually(() =>
      expect(target.textContent).toContain('Nothing here for your role')
    );
    expect(target.querySelector('[data-testid="section-body"]')).toBeNull();
    expect(navigation.goto).not.toHaveBeenCalled();
  });

  it('redirects trailing-slash section index paths with replace: true', async () => {
    navigation.url = new URL('http://console.test/members/');
    serve(() => json({}), ['read', 'self']);
    mountWithState(SectionLayout, { children: body });

    await eventually(() =>
      expect(navigation.goto).toHaveBeenCalledWith('/members/sessions', {
        replace: true
      })
    );
  });

  it('renders authorized section content directly', async () => {
    navigation.url = new URL('http://console.test/guardrails/checks');
    serve(() => json({}), ['read']);
    const { target } = mountWithState(SectionLayout, { children: body });

    await eventually(() =>
      expect(
        target.querySelector('[data-testid="section-body"]')
      ).not.toBeNull()
    );
  });
});
