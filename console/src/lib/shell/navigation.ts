import type { Path } from '$app/types';
import { activeTab, isAtOrBelow } from '#lib/components/tabLinks.js';
import { allows, type Grant } from '#lib/session/authorization.js';
import type { IconName } from '#lib/components/icons.js';
import type { ManagementRoute } from '#lib/management/requirements.js';
import {
  NAVIGATION_SECTIONS,
  OVERVIEW,
  PLAYGROUND,
  PROFILE,
  SETTINGS,
  tab,
  type NavigationItem,
  type NavigationLeaf,
  type NavigationSection
} from './navigationTree.js';

export { NAVIGATION_SECTIONS };

export type VisibleItem = {
  readonly item: NavigationItem;
  readonly href: string;
  readonly tabs: readonly NavigationLeaf[];
};

export type VisibleSection = {
  readonly id: string;
  readonly label: string;
  readonly defaultExpanded: boolean;
  readonly optional: boolean;
  readonly items: readonly VisibleItem[];
};

export type NavigationVisibility = {
  readonly agentsActive?: boolean;
  readonly codeModeActive?: boolean;
  readonly includeOptional?: boolean;
};

export type PaletteEntry = {
  readonly label: string;
  readonly href: string;
  readonly group: string;
  readonly icon: IconName;
};

const createAction = (label: string, path: Path, icon: IconName, route: ManagementRoute, query?: string) => {
  const leaf = tab(label, path, route);
  return { ...leaf, href: query ? `${leaf.href}?${query}` : leaf.href, group: 'Create', icon };
};

const CREATE_ACTIONS: readonly (PaletteEntry & NavigationLeaf)[] = [
  createAction('Add a provider', 'providers/new', 'provider', 'POST /api/v1/providers'),
  createAction('Create a route', 'routes/new', 'route', 'POST /api/v1/route-drafts'),
  createAction('Create an API key', 'keys/new', 'key', 'POST /api/v1/api-keys'),
  createAction(
    'Import LiteLLM config',
    'settings/configuration',
    'export',
    'POST /api/v1/configuration/import/litellm',
    'format=litellm'
  ),
  createAction(
    'Import Portkey config',
    'settings/configuration',
    'export',
    'POST /api/v1/configuration/import/portkey',
    'format=portkey'
  ),
  createAction('Invite a member', 'members/invitations', 'access', 'POST /api/v1/invitations'),
  createAction('Start an investigation', 'investigations/new', 'search', 'POST /api/v1/investigations')
];

const leafVisible = (leaf: NavigationLeaf, grant: Grant) => !leaf.route || allows(grant, leaf.route);

export function visibleItem(item: NavigationItem, grant: Grant): VisibleItem | null {
  const tabs = (item.tabs ?? [item]).filter((leaf) => leafVisible(leaf, grant));
  if (!tabs.length) return null;
  return { item, href: tabs[0].href, tabs: item.tabs ? tabs : [] };
}

function sectionVisible(section: NavigationSection, visibility: NavigationVisibility): boolean {
  if (!section.optional || visibility.includeOptional) return true;
  return visibility.agentsActive === true || visibility.codeModeActive === true;
}

export function visibleSections(grant: Grant, visibility: NavigationVisibility = {}): readonly VisibleSection[] {
  return NAVIGATION_SECTIONS.flatMap((section) => {
    if (!sectionVisible(section, visibility)) return [];
    const items = section.items
      .map((item) => visibleItem(item, grant))
      .filter((item): item is VisibleItem => item !== null);
    return items.length
      ? [
          {
            id: section.id,
            label: section.label,
            defaultExpanded: section.defaultExpanded !== false,
            optional: section.optional === true,
            items
          }
        ]
      : [];
  });
}

export function hiddenOptionalSections(grant: Grant, visibility: NavigationVisibility = {}): readonly VisibleSection[] {
  return NAVIGATION_SECTIONS.flatMap((section) => {
    if (!section.optional || sectionVisible(section, visibility)) return [];
    const items = section.items
      .map((item) => visibleItem(item, grant))
      .filter((item): item is VisibleItem => item !== null);
    return items.length
      ? [
          {
            id: section.id,
            label: section.label,
            defaultExpanded: section.defaultExpanded !== false,
            optional: true,
            items
          }
        ]
      : [];
  });
}

const ALL_ITEMS: readonly NavigationItem[] = [
  OVERVIEW,
  PLAYGROUND,
  ...NAVIGATION_SECTIONS.flatMap((section) => section.items),
  SETTINGS,
  PROFILE
];

export function sectionForItem(item: NavigationItem | undefined): NavigationSection | undefined {
  if (!item) return undefined;
  return NAVIGATION_SECTIONS.find((section) => section.items.includes(item));
}

const sectionOf = (item: NavigationItem) => sectionForItem(item)?.label;

export function owningItem(path: string): NavigationItem | undefined {
  const scored = ALL_ITEMS.map((item) => ({
    item,
    depth: Math.max(
      ...[item.href, ...(item.tabs ?? []).map((tab) => tab.href)].map((href) =>
        isAtOrBelow(path, href) ? href.length : -1
      )
    )
  })).filter(({ depth }) => depth >= 0);
  return scored.reduce<(typeof scored)[number] | undefined>(
    (best, entry) => (!best || entry.depth > best.depth ? entry : best),
    undefined
  )?.item;
}

export type Crumb = { readonly label: string; readonly href?: string };

export function breadcrumbs(path: string, grant: Grant): readonly Crumb[] {
  const item = owningItem(path);
  if (!item || item === OVERVIEW) return [];
  const section = sectionOf(item);
  const visible = visibleItem(item, grant);
  const tab = activeTab(path, visible?.tabs ?? []);
  const leafHref = tab?.href ?? item.tabs?.[0].href ?? item.href;
  const normalized = path === '/' ? '/' : path.replace(/\/+$/, '');
  const detailSuffix =
    normalized !== leafHref && normalized.startsWith(`${leafHref}/`) ? normalized.slice(leafHref.length + 1) : '';
  const lastSegment = detailSuffix.split('/').filter(Boolean).at(-1);
  const detailLabel =
    lastSegment === 'new' ? 'New' : lastSegment === 'revisions' ? 'Revisions' : lastSegment ? 'Details' : null;
  return [
    ...(section ? [{ label: section }] : []),
    { label: item.label, href: visible?.href },
    ...(tab && tab.label !== item.label ? [{ label: tab.label, href: tab.href }] : []),
    ...(detailLabel ? [{ label: detailLabel }] : [])
  ];
}

export function paletteEntries(grant: Grant, visibility: NavigationVisibility = {}): readonly PaletteEntry[] {
  const pinned = [OVERVIEW, PLAYGROUND, SETTINGS, PROFILE]
    .map((item) => visibleItem(item, grant))
    .filter((item): item is VisibleItem => item !== null);
  const pages = [
    ...pinned.map((visible) => ({ section: 'Go to', visible })),
    ...visibleSections(grant, visibility).flatMap((section) =>
      section.items.map((visible) => ({ section: section.label, visible }))
    )
  ].flatMap(({ section, visible }) => [
    { label: visible.item.label, href: visible.href, group: section, icon: visible.item.icon },
    ...visible.tabs
      .filter((tab) => tab.label !== visible.item.label)
      .map((tab) => ({
        label: `${visible.item.label} › ${tab.label}`,
        href: tab.href,
        group: section,
        icon: visible.item.icon
      }))
  ]);
  const actions = CREATE_ACTIONS.filter((action) => leafVisible(action, grant)).map(({ label, href, group, icon }) => ({
    label,
    href,
    group,
    icon
  }));
  return [...actions, ...pages];
}
