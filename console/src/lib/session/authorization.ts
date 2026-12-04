import {
  MANAGEMENT_REQUIREMENTS,
  type ManagementOperation,
  type ManagementRoute
} from '#lib/management/requirements.js';
import type { components } from '#lib/management/schema.js';

export type Grant = {
  readonly operations: readonly ManagementOperation[];
  readonly access_scope: components['schemas']['UserResponse']['access_scope'];
};

export function allows(
  grant: Grant | null | undefined,
  route: ManagementRoute
): boolean {
  if (!grant) return false;
  const requirement = MANAGEMENT_REQUIREMENTS[route];
  if (requirement.public) return true;
  return requirement.alternatives.some(
    (alternative) =>
      alternative.kind === 'user' &&
      alternative.operations.every((operation) =>
        grant.operations.includes(operation)
      ) &&
      (!alternative.installation || grant.access_scope === 'global')
  );
}

export function holds(
  grant: Grant | null | undefined,
  operation: ManagementOperation
): boolean {
  return grant?.operations.includes(operation) ?? false;
}
