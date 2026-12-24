import { isJsonObject, parseJson } from '#lib/editing/json.js';
import { errorMessage } from '#lib/management/http.js';
import { isFixedRole, type FixedRole } from '#lib/session/authorization.js';

export type RoleMappingEntry = { claim_value: string; role: FixedRole; [key: string]: unknown };

export type RoleMappingRow = { id: number; claimValue: string; role: FixedRole; extra: Record<string, unknown> };

export const ROLE_MAPPING_EMAIL_TEMPLATE = JSON.stringify(
  [{ claim_value: 'owner@example.com', role: 'owner' }],
  null,
  2
);

export const ROLE_MAPPING_GROUP_TEMPLATE = JSON.stringify(
  [{ claim_value: 'platform-team', role: 'operator' }],
  null,
  2
);

export function parseRoleMappingJson(
  text: string
): { ok: true; value: RoleMappingEntry[] } | { ok: false; error: string } {
  if (!text.trim()) return { ok: true, value: [] };
  const parsed = parseJson(text);
  if (!parsed.ok) return { ok: false, error: errorMessage(parsed.error, 'Enter valid JSON.') };
  if (!Array.isArray(parsed.value)) return { ok: false, error: 'Role mappings must be a JSON array.' };

  const entries: RoleMappingEntry[] = [];
  for (let index = 0; index < parsed.value.length; index += 1) {
    const item = parsed.value[index];
    if (!isJsonObject(item)) {
      return { ok: false, error: `Mapping ${index + 1} must be a JSON object.` };
    }
    const claimValue = typeof item.claim_value === 'string' ? item.claim_value.trim() : '';
    if (!claimValue) {
      return { ok: false, error: `Mapping ${index + 1} must include a claim_value.` };
    }
    const role = typeof item.role === 'string' ? item.role.trim() : '';
    if (!isFixedRole(role)) {
      return { ok: false, error: `Mapping “${claimValue}” has an invalid fixed role.` };
    }
    entries.push({ ...item, claim_value: claimValue, role });
  }
  return { ok: true, value: entries };
}

export function readRoleMappingRows(
  text: string
): { claimValue: string; role: FixedRole; extra: Record<string, unknown> }[] | null {
  if (!text.trim()) return [];
  const parsed = parseJson(text);
  if (!parsed.ok || !Array.isArray(parsed.value)) return null;

  const rows: { claimValue: string; role: FixedRole; extra: Record<string, unknown> }[] = [];
  for (const item of parsed.value) {
    if (!isJsonObject(item)) return null;
    if (typeof item.claim_value !== 'string' || typeof item.role !== 'string' || !isFixedRole(item.role)) {
      return null;
    }
    const extra: Record<string, unknown> = {};
    for (const [key, val] of Object.entries(item)) {
      if (key !== 'claim_value' && key !== 'role') extra[key] = val;
    }
    rows.push({ claimValue: item.claim_value, role: item.role, extra });
  }
  return rows;
}

export function serializeRoleMappingRows(
  rows: readonly Pick<RoleMappingRow, 'claimValue' | 'role' | 'extra'>[]
): string {
  const entries = rows
    .filter((row) => row.claimValue.trim() !== '')
    .map((row) => ({ ...row.extra, claim_value: row.claimValue.trim(), role: row.role }));
  return JSON.stringify(entries, null, 2);
}
