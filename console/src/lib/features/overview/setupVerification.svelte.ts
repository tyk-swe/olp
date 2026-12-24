const STORAGE_KEY = 'olp-first-request-verified';

let revision = $state(0);
let fallbackVerified = $state(false);

function readStored(): boolean | null {
  try {
    const storage = globalThis.localStorage;
    if (!storage) return null;
    return storage.getItem(STORAGE_KEY) === '1';
  } catch {
    return null;
  }
}

export function isFirstRequestVerified(): boolean {
  void revision;
  const stored = readStored();
  return stored ?? fallbackVerified;
}

export function markFirstRequestVerified(): void {
  fallbackVerified = true;
  try {
    globalThis.localStorage?.setItem(STORAGE_KEY, '1');
  } catch {
    // Keep the in-memory flag when browser storage is unavailable.
  }
  revision += 1;
}

export function resetFirstRequestVerification(): void {
  fallbackVerified = false;
  try {
    globalThis.localStorage?.removeItem(STORAGE_KEY);
  } catch {
    // Ignore storage errors during reset.
  }
  revision += 1;
}
