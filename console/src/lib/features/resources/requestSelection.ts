import { confirmDiscardChanges } from '#lib/editing/unsavedChanges.js';

/** Wait for the discard decision before changing the active request draft.
 * SelectField's internal binding has already selected the requested option. */
export async function changeResourceSelection(
  control: HTMLSelectElement,
  current: string,
  dirty: boolean,
  apply: (next: string) => void
) {
  const next = control.value;
  if (next === current) return;
  if (dirty) {
    const confirmed = await confirmDiscardChanges(true);
    if (!control.isConnected) return;
    if (!confirmed) {
      control.value = current;
      return;
    }
  }
  apply(next);
}
