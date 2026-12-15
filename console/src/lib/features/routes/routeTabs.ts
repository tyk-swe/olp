import { resolve } from '$app/paths';
import type { TabLink } from '#lib/components/tabLinks.js';

export const routeTabs = (draftId: string, routeId: string): readonly TabLink[] => [
  { label: 'Draft', href: resolve(`routes/${draftId}?draft=1`) },
  { label: 'Revision history', href: resolve(`routes/${routeId}/revisions`) }
];
