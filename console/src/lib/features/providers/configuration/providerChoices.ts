import type {
  ProviderKind,
  ProviderKindCapability,
  ProviderProfile,
  ProviderVendor
} from '#lib/domain/providers/api.js';
import { createProviderDraft, emptyProviderOptions, type ProviderDraft } from '../providerEditor';
import { vendorSpeaks } from './profiles';

const defaults = {
  openai: 'openai-chat',
  anthropic: 'anthropic-messages',
  gemini: 'gemini-generation',
  azure_openai: 'azure-v1-chat',
  vertex_ai: 'vertex-gemini',
  bedrock: 'bedrock-converse',
  sagemaker: 'sagemaker-openai-chat',
  watsonx: 'watsonx-chat',
  azure_ai_search: 'azure-ai-search',
  openai_compatible: 'compatible-chat',
  plugin: ''
} satisfies Record<ProviderKind, string>;

export const groups = ['Popular', 'Cloud platforms', 'OpenAI-compatible', 'Custom & Plugins'] as const;

function group(kind: ProviderKind, id: string) {
  if (kind === 'plugin' || id === 'openai_compatible') return groups[3];
  if (kind === 'openai_compatible') return groups[2];
  return ['openai', 'anthropic', 'gemini'].includes(kind) ? groups[0] : groups[1];
}

export function providerChoices(
  kinds: ProviderKindCapability[],
  vendors: ProviderVendor[],
  profiles: ProviderProfile[]
) {
  return kinds.flatMap((spec) => {
    const available = vendors.filter((vendor) => vendor.connector === spec.kind);
    const ids = available.map((vendor) => vendor.id);
    const extra = spec.presets.filter((preset) => !ids.includes(preset.id)).map((preset) => preset.id);
    const fallback = !ids.length || (spec.kind === 'openai_compatible' && !ids.includes(spec.kind));
    return [...ids, ...extra, ...(fallback ? [spec.kind] : [])].map((id) => {
      const vendor = available.find((entry) => entry.id === id);
      const preset = spec.presets.find((entry) => entry.id === id);
      const compatible = profiles.filter(
        (profile) => profile.kind === spec.kind && vendorSpeaks(profile, vendor?.dialects)
      );
      const profile =
        spec.kind === 'plugin'
          ? undefined
          : (compatible.find((entry) => entry.id === defaults[spec.kind]) ?? compatible[0]);
      const label = vendor?.name ?? preset?.label ?? spec.label;
      return {
        id,
        label,
        group: group(spec.kind, id),
        spec,
        vendorId: vendor?.id ?? preset?.id ?? null,
        endpoint: preset?.endpoint || vendor?.endpoint || null,
        placeholder: preset?.placeholder ?? false,
        authMode: preset?.auth_mode ?? spec.default_auth_mode,
        profileId: preset?.profile_id ?? profile?.id ?? '',
        revision: preset?.profile_revision ?? profile?.revision ?? ''
      };
    });
  });
}

export type ProviderChoice = ReturnType<typeof providerChoices>[number];

export function selectedChoice(choices: ProviderChoice[], draft: ProviderDraft) {
  const target = draft.presetId || draft.options?.vendor_id || '';
  return (
    (target
      ? choices.find(
          (choice) => choice.id === target || (choice.vendorId === target && choice.spec.kind === draft.kind)
        )
      : undefined) ??
    choices.find((choice) => choice.id === draft.kind) ??
    choices.find((choice) => choice.spec.kind === draft.kind)
  );
}

export function choiceDraft(choice: ProviderChoice, previous?: ProviderDraft, suggested?: string) {
  const draft = createProviderDraft(choice.spec);
  draft.options = { ...emptyProviderOptions(), vendor_id: choice.vendorId };
  draft.endpoint = choice.endpoint ?? '';
  draft.authMode = choice.authMode;
  draft.profileId = choice.profileId;
  draft.profileRevision = choice.revision;
  draft.projectId = previous?.projectId ?? '';
  draft.name = previous?.name.trim() && previous.name !== suggested ? previous.name : choice.label;
  return draft;
}
