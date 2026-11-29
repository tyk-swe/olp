import { FIXED_ROLES } from '#lib/management/enums.js';

export type FixedRole = (typeof FIXED_ROLES)[number];

const FIXED_ROLE_SET = new Set<string>(FIXED_ROLES);

export function isFixedRole(value: unknown): value is FixedRole {
  return typeof value === 'string' && FIXED_ROLE_SET.has(value);
}
