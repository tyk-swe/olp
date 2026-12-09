import { resolve } from '$app/paths';
import type { Path } from '$app/types';
import type { IconName } from '#lib/components/icons.js';
import type { ManagementRoute } from '#lib/management/requirements.js';
import type { NavigationItem, NavigationLeaf } from './types.js';

type ItemOptions = { readonly route?: ManagementRoute; readonly tabs?: readonly NavigationLeaf[] };

export const tab = (label: string, path: Path, route?: ManagementRoute): NavigationLeaf => ({
  label,
  href: resolve(path),
  ...(route ? { route } : {})
});

export const item = (
  label: string,
  path: Path,
  icon: IconName,
  description?: string,
  { route, tabs }: ItemOptions = {}
): NavigationItem => ({
  label,
  href: resolve(path),
  icon,
  ...(description ? { description } : {}),
  ...(route ? { route } : {}),
  ...(tabs ? { tabs } : {})
});
