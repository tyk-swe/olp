import { formProblem, type Validation } from '#lib/editing/validation.js';
import { isFixedRole, type FixedRole } from '#lib/session/fixedRole.js';

export type RoleMapping = { claim_value: string; role: FixedRole };

export function parseRoleMappings(
  value: string
): Validation<RoleMapping[], never> {
  const mappings: RoleMapping[] = [];
  for (const raw of value.split('\n')) {
    const line = raw.trim();
    if (!line) continue;
    const separator = line.lastIndexOf('=');
    if (separator < 1)
      return formProblem(`Mapping “${line}” must use claim-value=role.`);
    const claim_value = line.slice(0, separator).trim();
    const role = line.slice(separator + 1).trim();
    if (!isFixedRole(role))
      return formProblem(`Mapping “${line}” has an invalid fixed role.`);
    mappings.push({ claim_value, role });
  }
  return { ok: true, value: mappings };
}
