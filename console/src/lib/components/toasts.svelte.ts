export type ToastTone = 'success' | 'info' | 'warning' | 'danger';

export type ToastAction = { readonly label: string; readonly href: string };

export type Toast = {
  readonly id: number;
  readonly message: string;
  readonly tone: ToastTone;
  readonly action?: ToastAction;
};

export type ToastHold = 'pointer' | 'focus';

export type ToastStorage = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;

type Countdown =
  | { readonly state: 'running'; readonly timer: ReturnType<typeof setTimeout>; readonly deadline: number }
  | { readonly state: 'held'; readonly remaining: number; readonly holds: ReadonlySet<ToastHold> };

const DEFAULT_DURATION_MS = 5000;
const MIN_RESUME_MS = 600;
export const TOAST_DISMISS_ONLY_STORAGE_KEY = 'olp-toast-dismiss-only';

export function isAlertTone(tone: ToastTone): boolean {
  return tone === 'warning' || tone === 'danger';
}

function whenStorageAllows<T>(operation: () => T): T | null {
  try {
    return operation();
  } catch {
    return null;
  }
}

function readDismissOnly(storage: () => ToastStorage | undefined): boolean {
  return whenStorageAllows(() => storage()?.getItem(TOAST_DISMISS_ONLY_STORAGE_KEY)) === 'true';
}

class ToastQueue {
  items = $state<readonly Toast[]>([]);
  dismissOnly = $state(false);
  layer = $state(0);
  #next = 0;
  #countdowns = new Map<number, Countdown>();
  #storage: () => ToastStorage | undefined;

  constructor(storage: () => ToastStorage | undefined = () => globalThis.localStorage) {
    this.#storage = storage;
    this.dismissOnly = readDismissOnly(storage);
  }

  promote() {
    if (this.items.length) this.layer += 1;
  }

  push(message: string, tone: ToastTone = 'success', action?: ToastAction) {
    this.#next += 1;
    const id = this.#next;
    this.items = [...this.items, { id, message, tone, ...(action ? { action } : {}) }];
    if (!isAlertTone(tone) && !this.dismissOnly) {
      this.#countdowns.set(id, this.#start(id, DEFAULT_DURATION_MS));
    }
  }

  setDismissOnly(next: boolean) {
    this.dismissOnly = next;
    whenStorageAllows(() =>
      next
        ? this.#storage()?.setItem(TOAST_DISMISS_ONLY_STORAGE_KEY, 'true')
        : this.#storage()?.removeItem(TOAST_DISMISS_ONLY_STORAGE_KEY)
    );
    if (next) {
      for (const id of this.#countdowns.keys()) this.#stop(id);
      this.#countdowns.clear();
      return;
    }
    for (const toast of this.items) {
      if (!isAlertTone(toast.tone) && !this.#countdowns.has(toast.id)) {
        this.#countdowns.set(toast.id, this.#start(toast.id, DEFAULT_DURATION_MS));
      }
    }
  }

  hold(id: number, reason: ToastHold) {
    const countdown = this.#countdowns.get(id);
    if (!countdown) return;
    if (countdown.state === 'held') {
      this.#countdowns.set(id, { ...countdown, holds: new Set([...countdown.holds, reason]) });
      return;
    }
    clearTimeout(countdown.timer);
    this.#countdowns.set(id, {
      state: 'held',
      remaining: Math.max(MIN_RESUME_MS, countdown.deadline - Date.now()),
      holds: new Set([reason])
    });
  }

  release(id: number, reason: ToastHold) {
    const countdown = this.#countdowns.get(id);
    if (countdown?.state !== 'held') return;
    const holds = new Set([...countdown.holds].filter((hold) => hold !== reason));
    this.#countdowns.set(id, holds.size ? { ...countdown, holds } : this.#start(id, countdown.remaining));
  }

  dismiss(id: number) {
    this.#stop(id);
    this.#countdowns.delete(id);
    this.items = this.items.filter((toast) => toast.id !== id);
  }

  clear() {
    for (const id of this.#countdowns.keys()) this.#stop(id);
    this.#countdowns.clear();
    this.items = [];
  }

  #start(id: number, duration: number): Countdown {
    return { state: 'running', timer: setTimeout(() => this.dismiss(id), duration), deadline: Date.now() + duration };
  }

  #stop(id: number) {
    const countdown = this.#countdowns.get(id);
    if (countdown?.state === 'running') clearTimeout(countdown.timer);
  }
}

export function createToastQueue(storage?: () => ToastStorage | undefined) {
  return new ToastQueue(storage);
}

export const toasts = createToastQueue();

export const notify = (message: string, tone: ToastTone = 'success', action?: ToastAction) =>
  toasts.push(message, tone, action);
