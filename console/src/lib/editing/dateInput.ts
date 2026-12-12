export const INCOMPLETE_DATE_TIME = 'Enter a complete date and time, or leave it blank.';

export function holdsIncompleteDateTime(root: HTMLElement) {
  return Array.from(root.querySelectorAll<HTMLInputElement>('input[type="datetime-local"]')).some(
    (input) => input.validity.badInput
  );
}
