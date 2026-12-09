import { validated, type Validation } from '#lib/editing/validation.js';
import type { CapturePolicy, CreateCapturePolicyInput, UpdateCapturePolicyInput } from './api';

export type CapturePolicyDraft = {
  project: string;
  route: string;
  sink: string;
  ratio: string;
  include: CapturePolicy['include'];
  redactors: string[];
  redactorName: string;
  keyIds: string;
  endUsers: string;
  maxBytes: string;
  enabled: boolean;
  expiry: string | null | undefined;
  refreshRedactors: boolean;
};

export type CapturePolicyField = 'project' | 'route' | 'sink' | 'ratio' | 'include' | 'maxBytes';

export const capturePolicyServerFields: Readonly<Record<string, CapturePolicyField>> = {
  project_id: 'project',
  route_slug: 'route',
  sink: 'sink',
  sample_ratio: 'ratio',
  include: 'include',
  max_bytes: 'maxBytes'
};

type CapturePolicyRequests = { create: CreateCapturePolicyInput; update: UpdateCapturePolicyInput };

export function capturePolicyDraft(policy: CapturePolicy | null): CapturePolicyDraft {
  return {
    project: policy?.project_id ?? '',
    route: policy?.route_slug ?? '',
    sink: policy?.sink ?? '',
    ratio: policy?.sample_ratio ?? '1',
    include: policy ? [...policy.include] : ['input', 'output'],
    redactors: policy ? [...policy.redact] : [],
    redactorName: '',
    keyIds: policy?.key_ids.join(', ') ?? '',
    endUsers: policy?.end_user_digests.join(', ') ?? '',
    maxBytes: String(policy?.max_bytes ?? 65536),
    enabled: policy?.enabled ?? true,
    expiry: undefined,
    refreshRedactors: false
  };
}

function commaList(value: string) {
  return value
    .split(',')
    .map((item) => item.trim())
    .filter(Boolean);
}

export function validateCapturePolicy(
  draft: CapturePolicyDraft,
  current: CapturePolicy | null,
  projectRequired: boolean
): Validation<CapturePolicyRequests, CapturePolicyField> {
  const fieldErrors = {
    project: projectRequired && !draft.project ? 'Choose a project.' : undefined,
    sink: draft.sink ? undefined : 'Choose an installation sink.',
    ratio: draft.ratio.trim() ? undefined : 'Enter a sample ratio.',
    include: draft.include.length ? undefined : 'Choose at least one capture part.'
  };
  const maxBytes = Number(draft.maxBytes);
  if (!Number.isInteger(maxBytes) || maxBytes < 1)
    return { ok: false, fieldErrors, formError: 'Max bytes must be a positive integer.' };
  return validated<CapturePolicyRequests, CapturePolicyField>(fieldErrors, () => {
    const shared = {
      sink: draft.sink,
      sample_ratio: draft.ratio.trim(),
      include: [...draft.include],
      key_ids: commaList(draft.keyIds),
      end_user_digests: commaList(draft.endUsers),
      max_bytes: maxBytes,
      enabled: draft.enabled,
      ...(draft.expiry !== undefined ? { expires_at: draft.expiry } : {})
    };
    const redact = [...draft.redactors];
    return {
      update: {
        ...shared,
        ...(!current || draft.refreshRedactors || JSON.stringify(draft.redactors) !== JSON.stringify(current.redact)
          ? { redact }
          : {})
      },
      create: { project_id: draft.project || null, route_slug: draft.route.trim() || null, ...shared, redact }
    };
  });
}
