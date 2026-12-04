import { captureResult } from '#lib/editing/result.js';
import { formProblem, type Validation } from '#lib/editing/validation.js';
import { errorMessage } from '#lib/management/http.js';

export type InstallationBookmark = { name: string; origin: string };
const storageKey = 'olp.installations.v1';

const ORIGIN_ERROR =
  'Use an HTTPS installation origin, or HTTP on loopback, without a path or credentials.';

function parseOriginUrl(value: string): URL | null {
  try {
    return new URL(value);
  } catch {
    return null;
  }
}

export function installationOrigin(value: string): Validation<string, never> {
  const url = parseOriginUrl(value);
  if (!url) return formProblem(ORIGIN_ERROR);
  const loopback =
    url.hostname === 'localhost' ||
    url.hostname === '[::1]' ||
    /^127\.\d+\.\d+\.\d+$/.test(url.hostname);
  if (
    url.username ||
    url.password ||
    url.search ||
    url.hash ||
    url.pathname !== '/' ||
    (url.protocol !== 'https:' && !(url.protocol === 'http:' && loopback))
  ) {
    return formProblem(ORIGIN_ERROR);
  }
  return { ok: true, value: url.origin };
}

export function bookmarkOrigin(
  value: string,
  current: string,
  bookmarks: InstallationBookmark[]
): Validation<string, never> {
  const target = installationOrigin(value);
  if (!target.ok) return target;
  const hostname = new URL(target.value).hostname;
  for (const origin of [current, ...bookmarks.map((entry) => entry.origin)]) {
    if (origin !== target.value && new URL(origin).hostname === hostname) {
      return formProblem(
        'Use a distinct hostname for each installation. Browser cookies are shared across ports on the same hostname.'
      );
    }
  }
  return target;
}

export function readInstallations(
  storage: Pick<Storage, 'getItem'>
): InstallationBookmark[] {
  try {
    const value: unknown = JSON.parse(storage.getItem(storageKey) || '[]');
    if (!Array.isArray(value)) return [];
    const seen = new Set<string>();
    return value.slice(0, 20).flatMap((entry) => {
      if (
        !entry ||
        typeof entry.name !== 'string' ||
        typeof entry.origin !== 'string'
      )
        return [];
      const name = entry.name.trim();
      const parsed = installationOrigin(entry.origin);
      if (!parsed.ok || !name || name.length > 100 || seen.has(parsed.value))
        return [];
      seen.add(parsed.value);
      return [{ name, origin: parsed.value }];
    });
  } catch {
    return [];
  }
}

export function saveInstallations(
  storage: Pick<Storage, 'setItem'>,
  bookmarks: InstallationBookmark[]
) {
  storage.setItem(storageKey, JSON.stringify(bookmarks));
}

export function storedBookmarks(
  storage: () => Pick<Storage, 'getItem'>,
  current: string
): Validation<InstallationBookmark[], never> {
  const loaded = captureResult(() => readInstallations(storage()));
  if (!loaded.ok) return formProblem(errorMessage(loaded.error));
  const kept: InstallationBookmark[] = [];
  for (const entry of loaded.value) {
    if (bookmarkOrigin(entry.origin, current, kept).ok) kept.push(entry);
  }
  return { ok: true, value: kept };
}

export function addBookmark(
  storage: () => Pick<Storage, 'setItem'>,
  current: string,
  bookmarks: InstallationBookmark[],
  name: string,
  url: string
): Validation<InstallationBookmark[], never> {
  const target = bookmarkOrigin(url, current, bookmarks);
  if (!target.ok) return target;
  const label = name.trim();
  if (!label || label.length > 100)
    return formProblem('Use a name of 1–100 characters.');
  const next = [
    ...bookmarks.filter((entry) => entry.origin !== target.value),
    { name: label, origin: target.value }
  ];
  if (next.length > 20)
    return formProblem('Keep at most 20 installation bookmarks.');
  const saved = captureResult(() => saveInstallations(storage(), next));
  if (!saved.ok) return formProblem(errorMessage(saved.error));
  return { ok: true, value: next };
}

export function removeBookmark(
  storage: () => Pick<Storage, 'setItem'>,
  bookmarks: InstallationBookmark[],
  target: string
): Validation<InstallationBookmark[], never> {
  const next = bookmarks.filter((entry) => entry.origin !== target);
  const saved = captureResult(() => saveInstallations(storage(), next));
  if (!saved.ok) return formProblem(errorMessage(saved.error));
  return { ok: true, value: next };
}
