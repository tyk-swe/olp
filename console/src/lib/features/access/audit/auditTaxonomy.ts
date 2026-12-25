import type { EntityOption } from '#lib/components/entityOptions.js';
import { stateTitle } from '#lib/format.js';

type TaxonomyEntry = { readonly value: string; readonly label: string };

/**
 * Known backend audit action strings, ordered by operator triage frequency and domain.
 * Unlisted actions seen in loaded audit events or URL query parameters are merged dynamically.
 */
export const KNOWN_AUDIT_ACTIONS: readonly TaxonomyEntry[] = [
  { value: 'route.activate', label: 'Route activated' },
  { value: 'route.retire', label: 'Route retired' },
  { value: 'route_draft.create', label: 'Route draft created' },
  { value: 'route_draft.update', label: 'Route draft updated' },
  { value: 'route_draft.delete', label: 'Route draft deleted' },
  { value: 'route_draft.restore', label: 'Route draft restored' },
  { value: 'provider.create', label: 'Provider created' },
  { value: 'provider.update', label: 'Provider updated' },
  { value: 'provider.delete', label: 'Provider deleted' },
  { value: 'provider.discover', label: 'Provider models discovered' },
  { value: 'provider.credential.rotate', label: 'Provider credential rotated' },
  { value: 'provider.model.update', label: 'Provider model updated' },
  { value: 'api_key.create', label: 'API key created' },
  { value: 'api_key.update', label: 'API key updated' },
  { value: 'api_key.pause', label: 'API key paused' },
  { value: 'api_key.resume', label: 'API key resumed' },
  { value: 'api_key.rotate', label: 'API key rotated' },
  { value: 'api_key.revoke', label: 'API key revoked' },
  { value: 'api_key.reset_spend', label: 'API key spend reset' },
  { value: 'project.create', label: 'Project created' },
  { value: 'project.update', label: 'Project updated' },
  { value: 'project.delete', label: 'Project deleted' },
  { value: 'project.member.assign', label: 'Project member assigned' },
  { value: 'project.member.remove', label: 'Project member removed' },
  { value: 'organization.create', label: 'Organization created' },
  { value: 'organization.update', label: 'Organization updated' },
  { value: 'user.provision', label: 'User provisioned' },
  { value: 'user.update', label: 'User updated' },
  { value: 'user.deprovision', label: 'User deprovisioned' },
  { value: 'invitation.create', label: 'Invitation created' },
  { value: 'invitation.revoke', label: 'Invitation revoked' },
  { value: 'session.revoke', label: 'Session revoked' },
  { value: 'session.reauthenticate', label: 'Session reauthenticated' },
  { value: 'management_token.create', label: 'Management token created' },
  { value: 'management_token.revoke', label: 'Management token revoked' },
  { value: 'guardrail.create', label: 'Guardrail created' },
  { value: 'guardrail.update', label: 'Guardrail updated' },
  { value: 'guardrail.activate', label: 'Guardrail activated' },
  { value: 'guardrail.retire', label: 'Guardrail retired' },
  { value: 'guardrail_policy.create', label: 'Guardrail policy created' },
  { value: 'guardrail_policy.update', label: 'Guardrail policy updated' },
  { value: 'guardrail_policy.retire', label: 'Guardrail policy retired' },
  { value: 'notification_rule.create', label: 'Notification rule created' },
  { value: 'notification_rule.update', label: 'Notification rule updated' },
  { value: 'notification_rule.delete', label: 'Notification rule deleted' },
  { value: 'notification_destination.create', label: 'Notification destination created' },
  { value: 'notification_destination.update', label: 'Notification destination updated' },
  { value: 'notification_destination.delete', label: 'Notification destination deleted' },
  { value: 'budget_group.create', label: 'Budget group created' },
  { value: 'budget_group.update', label: 'Budget group updated' },
  { value: 'budget_group.delete', label: 'Budget group deleted' },
  { value: 'budget.increase.create', label: 'Budget increase created' },
  { value: 'budget.increase.revoke', label: 'Budget increase revoked' },
  { value: 'budget.increase_request.create', label: 'Budget increase request created' },
  { value: 'budget.increase_request.approve', label: 'Budget increase request approved' },
  { value: 'budget.increase_request.decline', label: 'Budget increase request declined' },
  { value: 'pricing_revision.create', label: 'Pricing revision created' },
  { value: 'pricing_discount.create', label: 'Pricing discount created' },
  { value: 'pricing_source.create', label: 'Pricing source created' },
  { value: 'pricing_source.update', label: 'Pricing source updated' },
  { value: 'pricing_source.refresh', label: 'Pricing source refreshed' },
  { value: 'pricing_source.publish', label: 'Pricing source published' },
  { value: 'rate_card.create', label: 'Rate card created' },
  { value: 'rate_card.publish', label: 'Rate card published' },
  { value: 'setting.update', label: 'Setting updated' },
  { value: 'configuration.apply', label: 'Configuration applied' },
  { value: 'plugin.install', label: 'Plugin installed' },
  { value: 'plugin.approve', label: 'Plugin approved' },
  { value: 'plugin.uninstall', label: 'Plugin uninstalled' },
  { value: 'oidc.configuration.update', label: 'OIDC configuration updated' },
  { value: 'saml.configuration.update', label: 'SAML configuration updated' },
  { value: 'scim.group.mapping.update', label: 'SCIM group mapping updated' },
  { value: 'workload_issuer.delete', label: 'Workload issuer deleted' },
  { value: 'export_sink.create', label: 'Export sink created' },
  { value: 'export_sink.update', label: 'Export sink updated' },
  { value: 'export_sink.delete', label: 'Export sink deleted' },
  { value: 'capture_policy.create', label: 'Capture policy created' },
  { value: 'capture_policy.update', label: 'Capture policy updated' },
  { value: 'capture_policy.delete', label: 'Capture policy deleted' },
  { value: 'cache.purge', label: 'Cache purged' },
  { value: 'master_key.rotate', label: 'Master key rotated' }
];

/**
 * Known backend audit resource_type strings.
 * Unlisted resource types seen in loaded audit events or URL query parameters are merged dynamically.
 */
export const KNOWN_AUDIT_RESOURCE_TYPES: readonly TaxonomyEntry[] = [
  { value: 'route', label: 'Route' },
  { value: 'route_draft', label: 'Route draft' },
  { value: 'provider', label: 'Provider' },
  { value: 'provider_credential', label: 'Provider credential' },
  { value: 'provider_model', label: 'Provider model' },
  { value: 'provider_slot', label: 'Provider slot' },
  { value: 'api_key', label: 'API key' },
  { value: 'project', label: 'Project' },
  { value: 'organization', label: 'Organization' },
  { value: 'user', label: 'User' },
  { value: 'invitation', label: 'Invitation' },
  { value: 'session', label: 'Session' },
  { value: 'management_token', label: 'Management token' },
  { value: 'guardrail', label: 'Guardrail' },
  { value: 'guardrail_policy', label: 'Guardrail policy' },
  { value: 'guardrail_attachment', label: 'Guardrail attachment' },
  { value: 'guardrail_credential', label: 'Guardrail credential' },
  { value: 'notification_rule', label: 'Notification rule' },
  { value: 'notification_destination', label: 'Notification destination' },
  { value: 'budget_group', label: 'Budget group' },
  { value: 'budget_increase', label: 'Budget increase' },
  { value: 'budget_increase_request', label: 'Budget increase request' },
  { value: 'pricing_revision', label: 'Pricing revision' },
  { value: 'pricing_discount', label: 'Pricing discount' },
  { value: 'pricing_source', label: 'Pricing source' },
  { value: 'rate_card', label: 'Rate card' },
  { value: 'setting', label: 'Setting' },
  { value: 'configuration', label: 'Configuration' },
  { value: 'plugin', label: 'Plugin' },
  { value: 'oidc_configuration', label: 'OIDC configuration' },
  { value: 'saml_configuration', label: 'SAML configuration' },
  { value: 'scim_group', label: 'SCIM group' },
  { value: 'workload_issuer', label: 'Workload issuer' },
  { value: 'export_sink', label: 'Export sink' },
  { value: 'sink', label: 'Signed usage sink' },
  { value: 'capture_policy', label: 'Capture policy' },
  { value: 'agent', label: 'Agent' },
  { value: 'mcp_server', label: 'MCP server' },
  { value: 'code_route', label: 'Code mode route' },
  { value: 'code_account', label: 'Code mode account' },
  { value: 'installation', label: 'Installation' }
];

const AUDIT_ACTION_LABELS = new Map(KNOWN_AUDIT_ACTIONS.map((entry) => [entry.value, entry.label]));
const AUDIT_RESOURCE_TYPE_LABELS = new Map(KNOWN_AUDIT_RESOURCE_TYPES.map((entry) => [entry.value, entry.label]));

function taxonomyLabel(labels: ReadonlyMap<string, string>, raw: string | null | undefined): string {
  const value = raw?.trim();
  if (!value) return 'Unknown';
  return labels.get(value) ?? stateTitle(value.replaceAll('.', ' '));
}

export function auditActionLabel(action: string | null | undefined): string {
  return taxonomyLabel(AUDIT_ACTION_LABELS, action);
}

export function auditResourceTypeLabel(resourceType: string | null | undefined): string {
  return taxonomyLabel(AUDIT_RESOURCE_TYPE_LABELS, resourceType);
}

function mergeTaxonomy(known: readonly TaxonomyEntry[], extras: Iterable<string | null | undefined>): EntityOption[] {
  const seen = new Set<string>();
  const options: EntityOption[] = [];

  for (const entry of known) {
    seen.add(entry.value);
    options.push({ value: entry.value, label: entry.label, detail: entry.value });
  }

  for (const raw of extras) {
    const value = raw?.trim();
    if (!value || seen.has(value)) continue;
    seen.add(value);
    options.push({ value, label: stateTitle(value.replaceAll('.', ' ')), detail: value });
  }

  return options;
}

export function auditActionOptions(extras: Iterable<string | null | undefined> = []): EntityOption[] {
  return mergeTaxonomy(KNOWN_AUDIT_ACTIONS, extras);
}

export function auditResourceTypeOptions(extras: Iterable<string | null | undefined> = []): EntityOption[] {
  return mergeTaxonomy(KNOWN_AUDIT_RESOURCE_TYPES, extras);
}
