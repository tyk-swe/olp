export type UnsavedChangesPrompt = {
  id: number;
  title: string;
  body: string;
  confirmLabel: string;
  finish: (confirmed: boolean) => void;
};

export const unsavedChangesPrompt = $state<{ current: UnsavedChangesPrompt | null }>({ current: null });

let nextID = 0;

export function requestDiscardConfirmation(options?: {
  title?: string;
  body?: string;
  confirmLabel?: string;
}): Promise<boolean> {
  if (unsavedChangesPrompt.current) return Promise.resolve(false);
  return new Promise((resolve) => {
    const id = ++nextID;
    const finish = (confirmed: boolean) => {
      if (unsavedChangesPrompt.current?.id !== id) return;
      unsavedChangesPrompt.current = null;
      resolve(confirmed);
    };
    unsavedChangesPrompt.current = {
      id,
      title: options?.title ?? 'Discard unsaved changes?',
      body: options?.body ?? 'You have unsaved edits that will be lost if you continue.',
      confirmLabel: options?.confirmLabel ?? 'Discard changes',
      finish
    };
  });
}
