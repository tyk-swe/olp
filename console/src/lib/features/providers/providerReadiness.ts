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
    : 'Provider disabled. It stops serving new traffic as soon as the update takes effect.';
}

export function providerStatus(current: ProviderStatusValue): string {
  if (providerDisabled(current)) return 'Disabled · not serving';
  if (current.pending_activation && current.active_revision != null)
    return `Revision ${current.active_revision} live · changes pending`;
  if (current.active_revision != null) return `Revision ${current.active_revision} active`;
  return stateTitle(current.state);
}

export function providerStatusTone(current: ProviderStatusValue): ProviderStatusTone {
  if (providerDisabled(current)) return 'danger';
  if (current.pending_activation) return 'warning';
  return current.active_revision != null ? 'success' : 'warning';
}
