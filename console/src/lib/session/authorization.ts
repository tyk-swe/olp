import { FIXED_ROLES } from '#lib/management/enums.js';
import {
  MANAGEMENT_REQUIREMENTS,
  MANAGEMENT_RULES,
  type Requirement,
  type ManagementOperation,
  type ManagementRoute
} from '#lib/management/requirements.js';
import type { components } from '#lib/management/schema.js';

export type FixedRole = (typeof FIXED_ROLES)[number];

const FIXED_ROLE_SET = new Set<string>(FIXED_ROLES);

export function isFixedRole(value: unknown): value is FixedRole {
  return typeof value === 'string' && FIXED_ROLE_SET.has(value);
}

export type Grant = {
  readonly operations: readonly ManagementOperation[];
  readonly access_scope: components['schemas']['UserResponse']['access_scope'];
};

export function allows(grant: Grant | null | undefined, route: ManagementRoute): boolean {
  if (!grant) return false;
  const requirement: Requirement = MANAGEMENT_RULES[MANAGEMENT_REQUIREMENTS[route]];
  if (requirement.public) return true;
  return requirement.alternatives.some(
    (alternative) =>
      alternative.operations.every((operation) => grant.operations.includes(operation)) &&
      (!alternative.installation || grant.access_scope === 'global')
  );
}

export function holds(grant: Grant | null | undefined, operation: ManagementOperation): boolean {
  return grant?.operations.includes(operation) ?? false;
}
