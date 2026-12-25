import { describe, expect, it } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { mountWithState } from '#test/mount.js';
import EntityLink from './EntityLink.svelte';

describe('EntityLink', () => {
  it('renders a clickable link when authorized and plain text when restricted', () => {
    serve(() => json({}), ['read']);
    const { target: allowed } = mountWithState(EntityLink, {
      kind: 'provider',
      id: 'prov-1',
      label: 'OpenAI Primary',
      copy: true,
      copyAriaLabel: 'Copy provider ID prov-1'
    });
    const link = allowed.querySelector('a');
    expect(link?.getAttribute('href')).toBe('/providers/prov-1');
    expect(link?.textContent?.trim()).toBe('OpenAI Primary');
    expect(allowed.querySelector('button[aria-label="Copy provider ID prov-1"]')).not.toBeNull();

    serve(() => json({}), []);
    const { target: restricted } = mountWithState(EntityLink, {
      kind: 'provider',
      id: 'prov-1',
      label: 'OpenAI Primary',
      copy: true,
      copyAriaLabel: 'Copy provider ID prov-1'
    });
    expect(restricted.querySelector('a')).toBeNull();
    expect(restricted.textContent).toContain('OpenAI Primary');
    expect(restricted.querySelector('button[aria-label="Copy provider ID prov-1"]')).not.toBeNull();
  });

  it('falls back to plain text without copy button when kind is null and copy is disabled', () => {
    serve(() => json({}), ['read']);
    const { target } = mountWithState(EntityLink, { kind: null, id: null, label: 'gpt-4o', strong: true });
    expect(target.querySelector('a')).toBeNull();
    expect(target.querySelector('strong')?.textContent?.trim()).toBe('gpt-4o');
    expect(target.querySelector('strong')?.getAttribute('title')).toBeNull();
    expect(target.querySelector('button')).toBeNull();
  });

  it('applies truncation class and exposes full label via title when truncate is enabled', () => {
    const longSlug = 'prod-customer-support-claude-3-7-sonnet-20250219';
    serve(() => json({}), ['read']);
    const { target: linked } = mountWithState(EntityLink, {
      kind: 'route',
      id: 'route-1',
      label: longSlug,
      strong: true,
      truncate: true,
      copy: true,
      copyAriaLabel: 'Copy route ID route-1'
    });
    expect(linked.querySelector('.entity-ref.truncate')).not.toBeNull();
    const anchor = linked.querySelector('a.entity-label');
    expect(anchor?.getAttribute('title')).toBe(longSlug);
    expect(linked.querySelector('button[aria-label="Copy route ID route-1"]')).not.toBeNull();

    const { target: plain } = mountWithState(EntityLink, {
      kind: null,
      id: null,
      label: longSlug,
      strong: true,
      truncate: true
    });
    expect(plain.querySelector('.entity-ref.truncate')).not.toBeNull();
    expect(plain.querySelector('strong.entity-label')?.getAttribute('title')).toBe(longSlug);
  });
});
