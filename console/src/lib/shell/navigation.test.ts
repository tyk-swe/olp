import { setupProgress } from '#lib/features/overview/setupProgress.js';
import { describe, expect, it } from 'vitest';
import type { Grant } from '#lib/session/authorization.js';
import { MANAGEMENT_RULES, type Requirement } from '#lib/management/requirements.js';
import {
  breadcrumbs,
  hiddenOptionalSections,
  NAVIGATION_SECTIONS,
  owningItem,
  paletteEntries,
  sectionForPath,
  visibleSections
} from '#lib/shell/navigation.js';
import { PROFILE, SETTINGS } from '#lib/shell/navigationTree.js';

const everyOperation = [
  ...new Set(
    MANAGEMENT_RULES.flatMap((requirement: Requirement) =>
      requirement.alternatives.flatMap((alternative) => alternative.operations)
    )
  )
];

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

  it('only offers create actions the grant can perform', () => {
    const labels = (grant: Grant) =>
      paletteEntries(grant)
        .filter((entry) => entry.group === 'Create')
        .map(({ label }) => label);

    expect(labels(fullGrant)).toContain('Create an API key');
    expect(labels(fullGrant)).toContain('Import LiteLLM config');
    expect(paletteEntries(fullGrant)).toContainEqual(
      expect.objectContaining({
        label: 'Import LiteLLM config',
        href: '/settings/configuration?format=litellm',
        group: 'Create'
      })
    );
    expect(labels({ operations: ['read'], access_scope: 'global' })).toEqual([]);
  });

  it('regroups navigation into four core sections and one optional Agents & Code mode section', () => {
    expect(NAVIGATION_SECTIONS.map(({ label }) => label)).toEqual([
      'Gateway',
      'Observe',
      'Spend',
      'Access',
      'Agents & Code mode'
    ]);

    const itemsIn = (label: string) =>
      NAVIGATION_SECTIONS.find((section) => section.label === label)?.items.map((item) => item.label);

    expect(itemsIn('Gateway')).toEqual(['Providers', 'Models', 'Routes', 'Guardrails', 'Plugins']);
    expect(itemsIn('Observe')).toEqual([
      'Requests',
      'Health',
      'Audit log',
      'Notifications',
      'Exports',
      'Media jobs',
      'Provider resources'
    ]);
    expect(itemsIn('Agents & Code mode')).toEqual([
      'Agents and tools',
      'MCP servers',
      'Activity',
      'Investigations',
      'My connections',
      'Code mode'
    ]);
  });

  it('uses consolidated section names in breadcrumbs', () => {
    expect(breadcrumbs('/providers', fullGrant).map(({ label }) => label)).toEqual(['Gateway', 'Providers']);
    expect(breadcrumbs('/code-mode/accounts', fullGrant).map(({ label }) => label)).toEqual([
      'Agents & Code mode',
      'Code mode',
      'Accounts'
    ]);
    expect(breadcrumbs('/identity/sso', fullGrant).map(({ label }) => label)).toEqual([
      'Access',
      'Identity',
      'Single sign-on'
    ]);
  });

  it('resolves the owning section for collapsed and optional routes to drive auto-expansion', () => {
    expect(sectionForPath('/identity/sso')?.id).toBe('access');
    expect(sectionForPath('/code-mode')?.id).toBe('agents-code');
    expect(sectionForPath('/code-mode')?.optional).toBe(true);
    expect(sectionForPath('/')).toBeUndefined();
  });

  it('hides optional Agents & Code mode by default until active or explicitly included', () => {
    const defaultLabels = visibleSections(fullGrant).map(({ label }) => label);
    expect(defaultLabels).toEqual(['Gateway', 'Observe', 'Spend', 'Access']);
    expect(hiddenOptionalSections(fullGrant).map(({ label }) => label)).toEqual(['Agents & Code mode']);

    expect(visibleSections(fullGrant, { agentsActive: true }).map(({ label }) => label)).toContain(
      'Agents & Code mode'
    );
    expect(visibleSections(fullGrant, { codeModeActive: true }).map(({ label }) => label)).toContain(
      'Agents & Code mode'
    );
    expect(hiddenOptionalSections(fullGrant, { codeModeActive: true })).toEqual([]);
    expect(visibleSections(fullGrant, { includeOptional: true }).map(({ label }) => label)).toContain(
      'Agents & Code mode'
    );
  });

  it('omits optional Agents & Code mode entries from the command palette unless active or included', () => {
    const inactive = paletteEntries(fullGrant, { agentsActive: false, codeModeActive: false });
    expect(inactive).toContainEqual(expect.objectContaining({ label: 'Identity › Single sign-on', group: 'Access' }));
    expect(inactive.filter((entry) => entry.group === 'Agents & Code mode')).toEqual([]);
    expect(paletteEntries(fullGrant).filter((entry) => entry.group === 'Agents & Code mode')).toEqual([]);

    const withAgents = paletteEntries(fullGrant, { agentsActive: true, codeModeActive: false });
    const agentsEntries = withAgents.filter((entry) => entry.group === 'Agents & Code mode');
    expect(agentsEntries).toHaveLength(18);
    expect(agentsEntries).toContainEqual(expect.objectContaining({ label: 'Code mode', group: 'Agents & Code mode' }));
    expect(agentsEntries).toContainEqual(
      expect.objectContaining({ label: 'Agents and tools › Toolsets', group: 'Agents & Code mode' })
    );

    const withCodeMode = paletteEntries(fullGrant, { agentsActive: false, codeModeActive: true });
    expect(withCodeMode.filter((entry) => entry.group === 'Agents & Code mode')).toHaveLength(18);
  });
});
