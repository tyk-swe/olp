import { setupProgress } from '#lib/features/overview/setupProgress.js';
import { describe, expect, it } from 'vitest';
import type { Grant } from '#lib/session/authorization.js';
import { MANAGEMENT_REQUIREMENTS, type ManagementOperation } from '#lib/management/requirements.js';
import {
  breadcrumbs,
  NAVIGATION_SECTIONS,
  owningItem,
  paletteEntries,
  visibleSections
} from '#lib/shell/navigation.js';
import { PROFILE, SETTINGS } from '#lib/shell/navigationTree.js';

const everyOperation = [
  ...new Set(
    Object.values(MANAGEMENT_REQUIREMENTS).flatMap((requirement) =>
      requirement.alternatives.flatMap((alternative) => alternative.operations)
    )
  )
] as ManagementOperation[];

const fullGrant: Grant = { operations: everyOperation, access_scope: 'global' };
const items = [...NAVIGATION_SECTIONS.flatMap((section) => section.items), SETTINGS];
const pages = items.flatMap((item) => (item.tabs ?? [item]).map((leaf) => [item.label, leaf.href] as const));

describe('navigation', () => {
  it.each(pages)('highlights %s on %s and its detail pages', (label, href) => {
    expect(owningItem(href)?.label).toBe(label);
    expect(owningItem(`${href}/detail`)?.label).toBe(label);
  });

  it.each([false, true])('keeps setup links aligned with navigation when completed is %s', (complete) => {
    const progress = setupProgress(
      {
        active_providers: 1,
        enabled_models: complete ? 1 : 0,
        active_routes: complete ? 1 : 0,
        usable_api_key: complete
      },
      fullGrant
    );
    const entries = paletteEntries(fullGrant);
    const destination = (label: string) => entries.find((entry) => entry.label === label)?.href;

    expect(`/${progress.steps[1].href}`).toBe(destination(complete ? 'Routes' : 'Create a route'));
    expect(`/${progress.steps[2].href}`).toBe(destination(complete ? 'API keys' : 'Create an API key'));
  });

  it('gives pages nested under another item to their own owner', () => {
    expect(owningItem('/settings/profile')).toBe(PROFILE);
    expect(owningItem('/agents/grants')?.label).toBe('My connections');
    expect(owningItem('/agents/toolsets')?.label).toBe('Agents and tools');
  });

  it('opens Routes directly for readers', () => {
    const routes = visibleSections({ operations: ['read'], access_scope: 'global' })
      .flatMap((section) => section.items)
      .find(({ item }) => item.label === 'Routes');
    expect(routes).toMatchObject({ href: '/routes', tabs: [] });
  });

  it('opens an item on the first tab the grant can read', () => {
    const members = visibleSections({ operations: ['access_read'], access_scope: 'global' })
      .flatMap((section) => section.items)
      .find(({ item }) => item.label === 'Members');

    expect(members?.href).toBe(members?.tabs[0]?.href);
    expect(members?.tabs.length).toBeGreaterThan(0);
  });

  it('names the section, page and tab in breadcrumbs', () => {
    expect(breadcrumbs('/pricing/discounts', fullGrant).map(({ label }) => label)).toEqual([
      'Spend',
      'Pricing',
      'Discounts'
    ]);
    expect(breadcrumbs('/', fullGrant)).toEqual([]);
  });

  it('links Members to Sessions for a viewer', () => {
    const viewer: Grant = { operations: ['read', 'usage', 'self'], access_scope: 'global' };
    expect(breadcrumbs('/members/sessions', viewer)).toContainEqual({ label: 'Members', href: '/members/sessions' });
  });

  it('appends a detail crumb with a clickable parent link on nested routes', () => {
    expect(breadcrumbs('/providers/prov_1', fullGrant)).toEqual([
      { label: 'Build' },
      { label: 'Providers', href: '/providers' },
      { label: 'Details' }
    ]);
    expect(breadcrumbs('/keys/new', fullGrant)).toEqual([
      { label: 'Access' },
      { label: 'API keys', href: '/keys' },
      { label: 'New' }
    ]);
    expect(breadcrumbs('/routes/rt_1/revisions', fullGrant)).toEqual([
      { label: 'Build' },
      { label: 'Routes', href: '/routes' },
      { label: 'Revisions' }
    ]);
  });

  it('only offers create actions the grant can perform', () => {
    const labels = (grant: Grant) =>
      paletteEntries(grant)
        .filter((entry) => entry.group === 'Create')
        .map(({ label }) => label);

    expect(labels(fullGrant)).toContain('Create an API key');
    expect(labels({ operations: ['read'], access_scope: 'global' })).toEqual([]);
  });
});
