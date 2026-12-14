import type { ProviderKind } from '#lib/domain/providers/api.js';
import type { ProviderProbe } from './providers';
import { stateLabel, stateTitle } from '#lib/format.js';

export type ProviderReadiness = {
  state: string;
  pending_activation?: boolean;
  connector_ready: boolean;
  enabled_model_count: number;
  last_probe_at?: string | null;
  last_probe_status?: string | null;
  updated_at: string;
};

export type ProviderStatusValue = Pick<ProviderReadiness, 'state'> & {
  active_revision?: number | null;
  pending_activation: boolean;
};

export type ProviderStatusTone = 'success' | 'warning' | 'danger';

export type ProbeSummary = Pick<ProviderProbe, 'probe_type' | 'detail' | 'discovered_models'>;

export function probeSummary(probe: ProbeSummary): string {
  const parts = [probe.detail, `${stateLabel(probe.probe_type)} probe`];
  if (probe.discovered_models != null) {
    parts.push(`${probe.discovered_models} model${probe.discovered_models === 1 ? '' : 's'} seen`);
  }
  return parts.join(' · ');
}

export function probeReady(current: ProviderReadiness | null | undefined): boolean {
  if (!current?.last_probe_at || current.last_probe_status !== 'succeeded') return false;
  return Date.parse(current.last_probe_at) >= Date.parse(current.updated_at);
}

export function certificationPrerequisiteReady(
  current: (ProviderReadiness & { configuration: { kind: ProviderKind } }) | null | undefined
): boolean {
  return current?.configuration.kind === 'openai_compatible' || probeReady(current);
}

export function activationReady(current: ProviderReadiness | null | undefined): boolean {
  return Boolean(
    (current?.state === 'draft' || (current?.state === 'active' && current.pending_activation)) &&
    current.connector_ready &&
    current.enabled_model_count > 0
  );
}

/**
 * A disabled provider serves nothing, so the disabled state outranks any
 * `active_revision` the API still reports on it. Both the status line and the
 * activation note read it in that order.
 */
export function providerDisabled(current: Pick<ProviderStatusValue, 'state'>): boolean {
  return current.state === 'disabled';
}

export function disableNotice(generation: number | null): string {
  return generation == null
    ? 'Provider disabled. No revision is serving traffic.'
    : `Provider disabled in runtime generation ${generation}.`;
}

export function providerStatus(current: ProviderStatusValue): string {
  if (providerDisabled(current)) return 'Disabled · not serving';
  if (current.pending_activation && current.active_revision != null)
    return `Revision ${current.active_revision} live · changes pending`;
  if (current.active_revision != null) return `Revision ${current.active_revision} active`;
  return stateTitle(current.state);
}

export const MAX_REVIEWED_CAPABILITIES = 64;

export function capabilityLimitReached(reviewedCount: number): boolean {
  return reviewedCount >= MAX_REVIEWED_CAPABILITIES;
}

export function providerStatusTone(current: ProviderStatusValue): ProviderStatusTone {
  if (providerDisabled(current)) return 'danger';
  if (current.pending_activation) return 'warning';
  return current.active_revision != null ? 'success' : 'warning';
}
