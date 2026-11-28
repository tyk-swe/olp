export const INCOMPLETE_DATE_TIME =
  'Enter a complete date and time, or leave it blank.';

export function holdsIncompleteDateTime(form: HTMLFormElement) {
  return Array.from(
    form.querySelectorAll<HTMLInputElement>('input[type="datetime-local"]')
  ).some((input) => input.validity.badInput);
}
