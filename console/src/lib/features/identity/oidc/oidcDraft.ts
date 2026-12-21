import { formProblem, validated, type Validation } from '#lib/editing/validation.js';
import { isFixedRole, type FixedRole } from '#lib/session/authorization.js';
import type { OidcConfiguration, OidcConfigurationInput } from './api';

type RoleMapping = { claim_value: string; role: FixedRole };

function parseRoleMappings(value: string): Validation<RoleMapping[], never> {
  const mappings: RoleMapping[] = [];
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

export type OidcDraft = {
  discoveryUrl: string;
  issuer: string;
  clientId: string;
  clientSecret: string;
  enabled: boolean;
  scopes: string;
  emailClaim: string;
  groupsClaim: string;
  defaultRole: string;
  emailMappings: string;
  groupMappings: string;
};
export type OidcField = Exclude<keyof OidcDraft, 'enabled'>;

export const oidcServerFields: Readonly<Record<string, OidcField>> = {
  discovery_url: 'discoveryUrl',
  issuer: 'issuer',
  client_id: 'clientId',
  client_secret: 'clientSecret',
  scopes: 'scopes',
  email_claim: 'emailClaim',
  groups_claim: 'groupsClaim',
  default_role: 'defaultRole',
  email_role_mappings: 'emailMappings',
  group_role_mappings: 'groupMappings'
};

function mappingLines(mappings: OidcConfiguration['email_role_mappings']) {
  return mappings.map((mapping) => `${mapping.claim_value}=${mapping.role}`).join('\n');
}

export function oidcDraft(saved?: OidcConfiguration | null): OidcDraft {
  return {
    discoveryUrl: saved?.discovery_url ?? '',
    issuer: saved?.issuer ?? '',
    clientId: saved?.client_id ?? '',
    clientSecret: '',
    enabled: saved?.enabled ?? false,
    scopes: saved?.scopes.join(' ') ?? 'openid profile email',
    emailClaim: saved?.email_claim ?? 'email',
    groupsClaim: saved?.groups_claim ?? 'groups',
    defaultRole: saved ? (saved.default_role ?? '') : 'viewer',
    emailMappings: mappingLines(saved?.email_role_mappings ?? []),
    groupMappings: mappingLines(saved?.group_role_mappings ?? [])
  };
}

export function validateOidc(draft: OidcDraft): Validation<OidcConfigurationInput, OidcField> {
  const issuer = draft.issuer.trim();
  const discoveryUrl = draft.discoveryUrl.trim();
  const clientId = draft.clientId.trim();
  const email = parseRoleMappings(draft.emailMappings);
  const groups = parseRoleMappings(draft.groupMappings);
  const fieldErrors = {
    issuer: !draft.enabled || URL.canParse(issuer) ? undefined : 'Enter the issuer URL.',
    discoveryUrl: !draft.enabled || URL.canParse(discoveryUrl) ? undefined : 'Enter the discovery URL.',
    clientId: !draft.enabled || clientId ? undefined : 'Enter the client ID.',
    emailMappings: email.ok ? undefined : email.formError,
    groupMappings: groups.ok ? undefined : groups.formError
  };
  if (!email.ok || !groups.ok) return { ok: false, fieldErrors };
  return validated<OidcConfigurationInput, OidcField>(fieldErrors, () => ({
    discovery_url: discoveryUrl,
    issuer,
    client_id: clientId,
    client_secret: draft.clientSecret || null,
    enabled: draft.enabled,
    scopes: draft.scopes.split(/\s+/).filter(Boolean),
    email_claim: draft.emailClaim.trim() || 'email',
    groups_claim: draft.groupsClaim.trim() || 'groups',
    default_role: draft.defaultRole || null,
    email_role_mappings: email.value,
    group_role_mappings: groups.value
  }));
}
