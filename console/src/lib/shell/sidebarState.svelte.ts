import type { NavigationSection } from './navigationTree.js';

export type SidebarStateEnvironment = { readonly storage: () => Pick<Storage, 'getItem' | 'setItem' | 'removeItem'> };

const storageKey = 'olp-sidebar-sections';

function whenStorageAllows<T>(operation: () => T): T | null {
  try {
    return operation();
  } catch {
    return null;
  }
}

export function parseSectionPreferences(value: string | null): Record<string, boolean> {
  if (!value) return {};
  try {
    const parsed: unknown = JSON.parse(value);
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {};
    const result: Record<string, boolean> = {};
    for (const [key, entry] of Object.entries(parsed)) {
      if (typeof entry === 'boolean') result[key] = entry;
    }
    return result;
  } catch {
    return {};
  }
}

export function createSidebarState(environment: SidebarStateEnvironment) {
  let persisted = parseSectionPreferences(whenStorageAllows(() => environment.storage().getItem(storageKey)));
  let overrides = $state<Record<string, boolean>>({ ...persisted });
  let moreModulesOpen = $state(false);

  function save(next: Record<string, boolean>) {
    persisted = next;
    whenStorageAllows(() => environment.storage().setItem(storageKey, JSON.stringify(next)));
  }

  return {
    isExpanded(section: Pick<NavigationSection, 'id' | 'defaultExpanded'>): boolean {
      const stored = overrides[section.id];
      return stored ?? section.defaultExpanded !== false;
    },
    toggle(section: Pick<NavigationSection, 'id' | 'defaultExpanded'>) {
      const nextValue = !(overrides[section.id] ?? section.defaultExpanded !== false);
      overrides = { ...overrides, [section.id]: nextValue };
      save({ ...persisted, [section.id]: nextValue });
    },
    expand(sectionId: string) {
      if (overrides[sectionId] === true) return;
      overrides = { ...overrides, [sectionId]: true };
    },
    get moreModulesOpen() {
      return moreModulesOpen;
    },
    toggleMoreModules() {
      moreModulesOpen = !moreModulesOpen;
    },
    revealOptional() {
      moreModulesOpen = true;
    }
  };
}

let shared: ReturnType<typeof createSidebarState> | undefined;

export function useSidebarState() {
  return (shared ??= createSidebarState({ storage: () => localStorage }));
}
