import { validateDisplayName as displayNameProblem } from '#lib/displayNamePolicy.js';
import { formProblem, type Validation } from '#lib/editing/validation.js';
import { validatePasswordPolicy } from '#lib/passwordPolicy.js';

export function validateDisplayName(value: string): Validation<string, never> {
  const problem = displayNameProblem(value);
  if (problem) return formProblem(problem);
  return { ok: true, value: value.trim() };
}

export function validatePassword(
  current: string,
  next: string,
  confirmation: string
): Validation<string, never> {
  if (!current) return formProblem('Enter your current password.');
  const password = validateNewPassword(next, confirmation);
  if (!password.ok) return password;
  if (current === password.value)
    return formProblem(
      'Choose a password different from the current password.'
    );
  return password;
}

export function validateNewPassword(
  next: string,
  confirmation: string
): Validation<string, never> {
  const { password, confirmPassword } = validatePasswordPolicy(
    next,
    confirmation,
    'New passwords do not match.'
  );
  const problem = password ?? confirmPassword;
  if (problem) return formProblem(problem);
  return { ok: true, value: next };
}
