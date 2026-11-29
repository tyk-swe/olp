export type ThemeChoice = 'system' | 'light' | 'dark';

export type ThemeEnvironment = {
  readonly storage: () => Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;
  readonly root: HTMLElement;
  readonly colorMetas: () => Iterable<HTMLMetaElement>;
};

const storageKey = 'olp-theme';

export function parseThemeChoice(value: string | null): ThemeChoice {
  return value === 'light' || value === 'dark' ? value : 'system';
}

function whenStorageAllows<T>(operation: () => T): T | null {
  try {
    return operation();
  } catch {
    return null;
  }
}

function apply(environment: ThemeEnvironment, choice: ThemeChoice) {
  if (choice === 'system') delete environment.root.dataset.theme;
  else environment.root.dataset.theme = choice;
  for (const meta of environment.colorMetas()) {
    const scheme = meta.dataset.scheme;
    meta.media =
      choice === 'system'
        ? `(prefers-color-scheme: ${scheme})`
        : choice === scheme
          ? 'all'
          : 'not all';
  }
}

export function createTheme(environment: ThemeEnvironment) {
  let choice = $state(
    parseThemeChoice(
      whenStorageAllows(() => environment.storage().getItem(storageKey))
    )
  );
  return {
    get choice() {
      return choice;
    },
    select(next: ThemeChoice) {
      choice = next;
      apply(environment, next);
      whenStorageAllows(() =>
        next === 'system'
          ? environment.storage().removeItem(storageKey)
          : environment.storage().setItem(storageKey, next)
      );
    }
  };
}

let shared: ReturnType<typeof createTheme> | undefined;

export function useTheme() {
  return (shared ??= createTheme({
    storage: () => localStorage,
    root: document.documentElement,
    colorMetas: () =>
      document.querySelectorAll<HTMLMetaElement>('meta[data-scheme]')
  }));
}
