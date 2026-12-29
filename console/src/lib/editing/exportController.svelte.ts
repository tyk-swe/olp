import { untrack } from 'svelte';
import { SvelteMap } from 'svelte/reactivity';
import { downloadBlob } from '#lib/download.js';
import { abortError, errorMessage } from '#lib/management/http.js';
import { usePrincipalLifetime } from './mutationIntent.svelte';

export type ExportSlotSpec = { readonly label: string; readonly fallback?: string };

export type ExportError<Slot extends string = string> = {
  readonly slot: Slot;
  readonly label: string;
  readonly message: string;
};

export type ExportRunOptions = {
  readonly fetch: (signal: AbortSignal) => Promise<BlobPart | Blob>;
  readonly filename: string;
  readonly type: string;
  readonly fallback?: string;
};

export function useExportController<const Slots extends Record<string, ExportSlotSpec>>(slots: Slots) {
  type Slot = Extract<keyof Slots, string>;
  const slotKeys = Object.keys(slots) as Slot[];
  const busySlots = new SvelteMap<Slot, boolean>();
  const errorSlots = new SvelteMap<Slot, string>();
  const controllers: Partial<Record<Slot, AbortController>> = {};
  let epoch = 0;

  function abortAll() {
    for (const slot of slotKeys) {
      const controller = controllers[slot];
      if (!controller) continue;
      delete controllers[slot];
      controller.abort();
    }
  }

  function reset() {
    untrack(() => {
      epoch += 1;
      abortAll();
      busySlots.clear();
      errorSlots.clear();
    });
  }

  const capture = usePrincipalLifetime(reset);

  const errors = $derived(
    slotKeys.flatMap((slot) => {
      const message = errorSlots.get(slot);
      return message ? [{ slot, label: slots[slot].label, message }] : [];
    })
  );

  function busy(slot: Slot): boolean {
    return busySlots.get(slot) ?? false;
  }

  function error(slot: Slot): string {
    return errorSlots.get(slot) ?? '';
  }

  function dismiss(slot?: Slot) {
    untrack(() => {
      if (slot === undefined) {
        errorSlots.clear();
      } else {
        errorSlots.delete(slot);
      }
    });
  }

  function abort(slot?: Slot) {
    untrack(() => {
      if (slot === undefined) {
        epoch += 1;
        abortAll();
        busySlots.clear();
        return;
      }
      const controller = controllers[slot];
      if (controller) {
        delete controllers[slot];
        controller.abort();
      }
      busySlots.delete(slot);
    });
  }

  async function run(slot: Slot, options: ExportRunOptions): Promise<boolean> {
    if (untrack(() => busySlots.get(slot))) return false;
    const alive = capture();
    const runEpoch = epoch;
    const controller = new AbortController();
    const isCurrent = () => alive() && epoch === runEpoch && controllers[slot] === controller;

    controllers[slot] = controller;
    busySlots.set(slot, true);
    errorSlots.delete(slot);

    try {
      const content = await options.fetch(controller.signal);
      if (!isCurrent() || controller.signal.aborted) return false;
      const blob = content instanceof Blob ? content : new Blob([content], { type: options.type });
      downloadBlob(blob, options.filename);
      return true;
    } catch (cause) {
      if (isCurrent() && !controller.signal.aborted && !abortError(cause)) {
        const fallback = options.fallback ?? slots[slot].fallback ?? 'The export could not be created.';
        errorSlots.set(slot, errorMessage(cause, fallback));
      }
      return false;
    } finally {
      if (controllers[slot] === controller) {
        delete controllers[slot];
        busySlots.delete(slot);
      }
    }
  }

  return {
    get errors(): readonly ExportError<Slot>[] {
      return errors;
    },
    get hasErrors(): boolean {
      return errors.length > 0;
    },
    busy,
    error,
    run,
    abort,
    dismiss,
    reset
  };
}
