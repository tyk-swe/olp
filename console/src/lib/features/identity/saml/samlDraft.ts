import { isJsonObject, parseJson } from '#lib/editing/json.js';
import { formProblem, type Validation } from '#lib/editing/validation.js';
import { errorMessage } from '#lib/management/http.js';
import { isFixedRole, type FixedRole } from '#lib/session/authorization.js';
import type { getSAML, SAMLWrite } from './api';

export type SamlRoleMapping = { claim_value: string; role: FixedRole };

export type SamlDraft = {
  enabled: boolean;
  metadata: string;
  email: string;
  groups: string;
  display: string;
  defaultRole: string;
  emailMappings: string;
  groupMappings: string;
  rotate: boolean;
};
export type SamlField = 'url' | Exclude<keyof SamlDraft, 'enabled' | 'rotate'>;

export const samlServerFields: Readonly<Record<string, SamlField>> = {
  metadata_xml: 'metadata',
  email_attribute: 'email',
  groups_attribute: 'groups',
  name_attribute: 'display',
  default_role: 'defaultRole',
  email_role_mappings: 'emailMappings',
  group_role_mappings: 'groupMappings'
};
export const samlImportServerFields: Readonly<Record<string, SamlField>> = { url: 'url' };

export const SAML_EMAIL_MAPPINGS_TEMPLATE = JSON.stringify(
  [{ claim_value: 'owner@example.com', role: 'owner' }],
  null,
  2
);
export const SAML_GROUP_MAPPINGS_TEMPLATE = JSON.stringify(
  [{ claim_value: 'platform-team', role: 'operator' }],
  null,
  2
);

export function parseSamlRoleMappingLines(value: string): Validation<SamlRoleMapping[], never> {
  const mappings: SamlRoleMapping[] = [];
  for (const raw of value.split('\n')) {
    const line = raw.trim();
    if (!line) continue;
    const separator = line.lastIndexOf('=');
    if (separator < 1) return formProblem(`Mapping “${line}” must use claim-value=role.`);
    const claim_value = line.slice(0, separator).trim();
    const role = line.slice(separator + 1).trim();
    if (!isFixedRole(role)) return formProblem(`Mapping “${line}” has an invalid fixed role.`);
    mappings.push({ claim_value, role });
  }
  return { ok: true, value: mappings };
}

export function formatSamlRoleMappingLines(jsonText: string): string | null {
  if (!jsonText.trim()) return '';
  const parsed = parseJson(jsonText);
  if (!parsed.ok || !Array.isArray(parsed.value)) return null;
  const lines: string[] = [];
  for (const entry of parsed.value) {
    if (!isJsonObject(entry)) return null;
    if (typeof entry.claim_value === 'string' && typeof entry.role === 'string') {
      lines.push(`${entry.claim_value}=${entry.role}`);
    }
  }
  return lines.join('\n');
}

export function syncSamlMappingsFromLines(
  linesText: string,
  existingJsonText: string
): { ok: true; json: string } | { ok: false; error: string } {
  const parsedLines = parseSamlRoleMappingLines(linesText);
  if (!parsedLines.ok) return { ok: false, error: parsedLines.formError ?? 'Invalid role mapping.' };
  const existingParsed = existingJsonText.trim() ? parseJson(existingJsonText) : null;
  const existingArray = existingParsed?.ok && Array.isArray(existingParsed.value) ? existingParsed.value : [];
  const merged = parsedLines.value.map((mapping, index) => {
    const byClaim = existingArray.find(
      (item): item is Record<string, unknown> => isJsonObject(item) && item.claim_value === mapping.claim_value
    );
    const byIndex = isJsonObject(existingArray[index]) ? existingArray[index] : undefined;
    const base = byClaim ?? byIndex ?? {};
    return { ...base, claim_value: mapping.claim_value, role: mapping.role };
  });
  return { ok: true, json: JSON.stringify(merged, null, 2) };
}

export function samlDraft(saved?: NonNullable<Awaited<ReturnType<typeof getSAML>>>): SamlDraft {
  return {
    enabled: saved?.enabled ?? false,
    metadata: saved?.metadata_xml ?? '',
    email: saved?.email_attribute ?? 'email',
    groups: saved?.groups_attribute ?? 'groups',
    display: saved?.name_attribute ?? 'name',
    defaultRole: saved?.default_role ?? '',
    emailMappings: JSON.stringify(saved?.email_role_mappings ?? [], null, 2),
    groupMappings: JSON.stringify(saved?.group_role_mappings ?? [], null, 2),
    rotate: false
  };
}

function parseMappings(
  text: string
): { ok: true; value: SAMLWrite['email_role_mappings'] } | { ok: false; error: string } {
  if (!text.trim()) return { ok: true, value: [] as SAMLWrite['email_role_mappings'] };
  const parsed = parseJson(text);
  if (!parsed.ok) return { ok: false, error: errorMessage(parsed.error, 'Enter valid JSON.') };
  if (!Array.isArray(parsed.value)) return { ok: false, error: 'Role mappings must be a JSON array.' };
  return { ok: true, value: parsed.value as SAMLWrite['email_role_mappings'] };
}

export function validateSaml(draft: SamlDraft): Validation<SAMLWrite, SamlField> {
  const email = parseMappings(draft.emailMappings);
  const groups = parseMappings(draft.groupMappings);
  if (!email.ok || !groups.ok)
    return {
      ok: false,
      fieldErrors: {
        emailMappings: email.ok ? undefined : email.error,
        groupMappings: groups.ok ? undefined : groups.error
      }
    };
  return {
    ok: true,
    value: {
      enabled: draft.enabled,
      metadata_xml: draft.metadata,
      email_attribute: draft.email.trim(),
      groups_attribute: draft.groups.trim(),
      name_attribute: draft.display.trim(),
      default_role: (draft.defaultRole || null) as SAMLWrite['default_role'],
      email_role_mappings: email.value,
      group_role_mappings: groups.value,
      rotate_signing_key: draft.rotate
    }
  };
}
