import type { Validation } from '#lib/editing/validation.js';
import { parseRoleMappingJson } from '../roleMappings';
import type { getSAML, SAMLWrite } from './api';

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

export function validateSaml(draft: SamlDraft): Validation<SAMLWrite, SamlField> {
  const email = parseRoleMappingJson(draft.emailMappings);
  const groups = parseRoleMappingJson(draft.groupMappings);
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
      email_role_mappings: email.value as SAMLWrite['email_role_mappings'],
      group_role_mappings: groups.value as SAMLWrite['group_role_mappings'],
      rotate_signing_key: draft.rotate
    }
  };
}
