import { lifecycleNotice } from '#lib/features/providers/provider-models/lifecycle.js';
import type { ProviderModelInventory } from '#lib/domain/providers/api.js';

export type EditableTarget = {
  providerModelId: string;
  priority: number;
  weight?: number;
  timeoutMs?: number;
  tags?: string[];
  shadowSampleRate?: number | null;
  /**
   * Facts the API reported for a target the draft already stores. A stored
   * target stays in the draft after its provider is disabled or its model
   * leaves the provider's activated revision, and then it is no longer in the
   * enabled-model inventory the picker offers — so the editor keeps its own
   * copy of the identity to render instead of dropping it. Absent on rows the
   * operator has just added.
   */
  stored?: { providerModelId: string; available: boolean; providerName: string; providerModel: string };
};

export function storedTargetLabel(target: EditableTarget): string {
  if (target.stored?.providerModelId !== target.providerModelId) return 'Unknown model';
  return `${target.stored.providerName} · ${target.stored.providerModel}`;
}

export function targetUnavailable(target: EditableTarget): boolean {
  return target.stored?.providerModelId === target.providerModelId && target.stored.available === false;
}

export type RouteModelOption = {
  id: string;
  providerId: string;
  providerName: string;
  upstreamModel: string;
  label: string;
  capabilities: ProviderModelInventory['model']['capabilities'];
  lifecycle: ProviderModelInventory['lifecycle'];
};

// A selected model remains available when the search or cursor changes.
export function missingModelIDs(targets: EditableTarget[], page: ProviderModelInventory[]): string {
  const visible = new Set(page.map((item) => item.model.id));
  return [...new Set(targets.map((target) => target.providerModelId).filter((id) => id && !visible.has(id)))]
    .sort()
    .join(',');
}

export function toRouteModelOptions(inventory: ProviderModelInventory[]): RouteModelOption[] {
  return inventory
    .filter((entry) => entry.available)
    .map((entry) => ({
      id: entry.model.id,
      providerId: entry.provider_id,
      providerName: entry.provider_name,
      upstreamModel: entry.model.upstream_model,
      label: `${entry.provider_name} · ${entry.model.display_name}`,
      capabilities: entry.model.capabilities,
      lifecycle: entry.lifecycle ?? null
    }));
}

export function providerModel(target: EditableTarget, modelOptions: RouteModelOption[]) {
  return modelOptions.find((option) => option.id === target.providerModelId);
}

export function retiringTargets(
  targets: { lifecycle?: ProviderModelInventory['lifecycle'] }[],
  today: Date = new Date()
): number {
  return targets.filter((target) => lifecycleNotice(target.lifecycle, today)).length;
}

export function newTarget(providerModelId = ''): EditableTarget {
  return { providerModelId, priority: 1, weight: 100, timeoutMs: 60000 };
}

export function sharedOperations(targets: EditableTarget[], options: RouteModelOption[]): string[] {
  const models = targets.flatMap((target) => providerModel(target, options) ?? []);
  const operations = new Set(models[0]?.capabilities.map(({ operation }) => operation));
  const shared = [...operations].filter((operation) =>
    models.every((model) => model.capabilities.some((capability) => capability.operation === operation))
  );
  return shared.length ? shared : ['generation'];
}
