import {
  behaviorForm,
  behaviorInput,
  behaviorErrors,
  behaviorServerFields,
  type BehaviorForm,
  type EnforcementMode
} from '#lib/features/budgets/budgetBehavior.js';
import { validRouteSlug } from '#lib/routeIdentity.js';
import {
  namedLimitEditors,
  namedLimitForm,
  namedLimitsInput,
  namedLimitsError,
  type NamedLimitRow
} from '#lib/features/budgets/namedLimits.js';
import { groupNames, groupNamesError } from '../route-groups/policy';
import { attributionForm, attributionInput, attributionError, type AttributionForm } from '../attribution/policy';
import { keyCIDRs } from './keyNetwork';
import { validateApiKey } from './keyValidation';
import { policyForm, policyInput, policyError, type PolicyForm } from '../end-users/policy';
import type { CreateApiKeyInput, UpdateApiKeyInput } from '#lib/features/access/api-keys/api.js';
import { INCOMPLETE_DATE_TIME } from '#lib/editing/dateInput.js';
import { normalizeDecimal, wholeNumber, type FieldErrors, type Validation } from '#lib/editing/validation.js';
import type { ApiKey } from '#lib/domain/api-keys/api.js';
import { dateTimeLocalValue } from '#lib/format.js';
import type { components } from '#lib/management/schema.js';

export type ApiKeyPolicyInput = CreateApiKeyInput & UpdateApiKeyInput;

export type ApiKeyFormState = BehaviorForm & {
  name: string;
  projectId: string;
  budgetGroupId: string;
  scopes: string[];
  allowedRoutes: string[];
  allowAllRoutes: boolean;
  allowedToolsets: string;
  allowedAgents: string;
  allowedRouteGroups: string;
  rotationIntervalDays: string;
  autoRotate: boolean;
  autoRotateOverlapSeconds: string;
  allowedCIDRs: string;
  requestsPerMinute: string;
  tokensPerMinute: string;
  maxConcurrency: string;
  runLimits: components['schemas']['WorkflowRunLimits'] | null;
  dailyCostLimit: string;
  monthlyCostLimit: string;
  weeklyCostLimit: string;
  totalCostLimit: string;
  budgetDuration: string;
  costBasis: string;
  enforcementMode: EnforcementMode;
  expiresAt: string;
  allowProviderState: boolean;
  responseMetadata: boolean;
  forbidResponseCache: boolean;
  endUserSource: '' | EndUserSource;
  endUserPolicy: PolicyForm;
  routeLimits: NamedLimitRow[];
  modelLimits: NamedLimitRow[];
  limitTemplate: string;
  allowedAttributionKeys: string[];
  attributionPolicy: AttributionForm;
  /** Admission classes; empty means normal, and a ceiling of the default. */
  priority: string;
  maxPriority: string;
};

type AdmissionPriority = components['schemas']['AdmissionPriority'];
export type EndUserSource = NonNullable<CreateApiKeyInput['end_user_source']>;

export function createApiKeyFormState(editing: ApiKey | null = null): ApiKeyFormState {
  return {
    name: editing?.name ?? '',
    projectId: '',
    budgetGroupId: editing?.budget_group_id ?? '',
    scopes: editing ? [...editing.scopes] : ['inference', 'models_read'],
    allowAllRoutes: Boolean(editing && !editing.allowed_routes.length && !editing.allowed_route_groups?.length),
    allowedRoutes: editing ? [...editing.allowed_routes] : [],
    allowedToolsets: (editing?.allowed_toolsets ?? []).join(', '),
    allowedAgents: (editing?.allowed_agents ?? []).join(', '),
    allowedRouteGroups: (editing?.allowed_route_groups ?? []).join(', '),
    rotationIntervalDays: editing?.rotation_interval_days?.toString() ?? '',
    autoRotate: editing?.auto_rotate ?? false,
    autoRotateOverlapSeconds: editing?.auto_rotate_overlap_seconds?.toString() ?? '',
    allowedCIDRs: editing?.allowed_cidrs?.join('\n') ?? '',
    requestsPerMinute: editing?.requests_per_minute?.toString() ?? '',
    tokensPerMinute: editing?.tokens_per_minute?.toString() ?? '',
    maxConcurrency: editing?.max_concurrency?.toString() ?? '',
    runLimits: editing?.run_limits ?? null,
    dailyCostLimit: editing?.budget.daily.limit ?? '',
    monthlyCostLimit: editing?.budget.monthly.limit ?? '',
    weeklyCostLimit: editing?.budget.weekly?.limit ?? '',
    totalCostLimit: editing?.total_cost_limit ?? editing?.budget.total?.limit ?? '',
    budgetDuration: editing?.budget_duration ?? '',
    costBasis: editing?.cost_basis ?? '',
    ...behaviorForm(editing),
    enforcementMode: editing?.enforcement_mode ?? 'hard',
    expiresAt: editing?.expires_at ? dateTimeLocalValue(editing.expires_at) : '',
    allowProviderState: editing?.allow_provider_state ?? false,
    responseMetadata: editing?.response_metadata ?? false,
    forbidResponseCache: editing?.forbid_response_cache ?? false,
    endUserSource: editing?.end_user_source ?? '',
    endUserPolicy: policyForm(editing?.end_user_policy),
    routeLimits: namedLimitForm(editing?.route_limits),
    modelLimits: namedLimitForm(editing?.model_limits),
    limitTemplate: editing?.limit_template ?? '',
    attributionPolicy: attributionForm(
      editing
        ? {
            required_attribution_keys: editing.required_attribution_keys ?? [],
            attribution_defaults: editing.attribution_defaults ?? {}
          }
        : null
    ),
    allowedAttributionKeys: editing ? [...editing.allowed_attribution_keys] : [],
    priority: editing?.priority ?? '',
    maxPriority: editing?.max_priority ?? ''
  };
}

function optionalWholeNumber(value: string): number | null {
  const trimmed = value.trim();
  return trimmed ? Number(trimmed) : null;
}

function optionalDecimal(value: string): string | null {
  return normalizeDecimal(value) || null;
}

/**
 * True while the expiry field still shows the edited key's saved expiry. The
 * field holds whole local minutes, so re-sending it would round the stored
 * instant down; an unchanged expiry is left out of the update instead.
 */
export type RotationForm = Pick<ApiKeyFormState, 'rotationIntervalDays' | 'autoRotate' | 'autoRotateOverlapSeconds'>;

export function rotationInput(form: RotationForm) {
  return {
    rotation_interval_days: form.rotationIntervalDays.trim() ? Number(form.rotationIntervalDays) : null,
    auto_rotate: form.autoRotate,
    auto_rotate_overlap_seconds: form.autoRotate ? optionalWholeNumber(form.autoRotateOverlapSeconds) : null
  };
}

export function rotationErrors(form: RotationForm): FieldErrors<'rotationIntervalDays' | 'autoRotateOverlapSeconds'> {
  const interval = form.rotationIntervalDays.trim()
    ? wholeNumber(
        form.rotationIntervalDays,
        { min: 1, max: 3650 },
        'Rotation interval must be a whole number of days from 1 to 3650.'
      )
    : form.autoRotate
      ? 'Set a rotation interval before enabling automatic rotation.'
      : undefined;
  const overlap =
    form.autoRotate && form.autoRotateOverlapSeconds.trim()
      ? wholeNumber(
          form.autoRotateOverlapSeconds,
          { min: 60, max: 86400 },
          'Auto-rotation overlap must be a whole number of seconds from 60 to 86400.'
        )
      : undefined;
  return {
    ...(interval ? { rotationIntervalDays: interval } : {}),
    ...(overlap ? { autoRotateOverlapSeconds: overlap } : {})
  };
}

function expiryUnchanged(state: ApiKeyFormState, editing: ApiKey | null = null): boolean {
  return Boolean(editing?.expires_at && state.expiresAt === dateTimeLocalValue(editing.expires_at));
}

export function buildApiKeyPolicyInput(state: ApiKeyFormState, editing: ApiKey | null = null): ApiKeyPolicyInput {
  const input: ApiKeyPolicyInput = {
    name: state.name.trim(),
    project_id: state.projectId || null,
    budget_group_id: state.budgetGroupId || null,
    scopes: state.scopes,
    allowed_routes: state.allowAllRoutes ? [] : state.allowedRoutes,
    allow_all_routes: state.allowAllRoutes,
    allowed_toolsets: groupNames(state.allowedToolsets),
    allowed_agents: groupNames(state.allowedAgents),
    allowed_route_groups: state.allowAllRoutes ? [] : groupNames(state.allowedRouteGroups),
    ...rotationInput(state),
    allowed_cidrs: keyCIDRs(state.allowedCIDRs),
    requests_per_minute: optionalWholeNumber(state.requestsPerMinute),
    tokens_per_minute: optionalWholeNumber(state.tokensPerMinute),
    max_concurrency: optionalWholeNumber(state.maxConcurrency),
    run_limits: state.runLimits,
    daily_cost_limit: optionalDecimal(state.dailyCostLimit),
    monthly_cost_limit: optionalDecimal(state.monthlyCostLimit),
    weekly_cost_limit: optionalDecimal(state.weeklyCostLimit),
    total_cost_limit: optionalDecimal(state.totalCostLimit),
    budget_duration: state.budgetDuration.trim() || null,
    ...(state.costBasis && state.costBasis !== editing?.cost_basis
      ? { cost_basis: state.costBasis as CreateApiKeyInput['cost_basis'] }
      : {}),
    enforcement_mode: state.enforcementMode,
    ...behaviorInput(state, state.enforcementMode, Boolean(editing)),
    expires_at: state.expiresAt ? new Date(state.expiresAt).toISOString() : null,
    allow_provider_state: state.allowProviderState,
    response_metadata: state.responseMetadata,
    forbid_response_cache: state.forbidResponseCache,
    end_user_source: state.endUserSource || null,
    end_user_policy: policyInput(state.endUserPolicy),
    route_limits: namedLimitsInput(state.routeLimits),
    model_limits: namedLimitsInput(state.modelLimits),
    limit_template: state.limitTemplate.trim() || null,
    allowed_attribution_keys: state.allowedAttributionKeys,
    required_attribution_keys: attributionInput(state.attributionPolicy)?.required_attribution_keys ?? [],
    attribution_defaults: attributionInput(state.attributionPolicy)?.attribution_defaults ?? {},
    priority: (state.priority || null) as AdmissionPriority | null,
    max_priority: (state.maxPriority || null) as AdmissionPriority | null
  };
  if (expiryUnchanged(state, editing)) delete input.expires_at;
  return input;
}

export type ApiKeyPolicyContext = { readonly kind: 'create' } | { readonly kind: 'update'; readonly key: ApiKey };
export type ApiKeyPolicyCommand =
  | { readonly kind: 'create'; readonly input: CreateApiKeyInput }
  | { readonly kind: 'update'; readonly key: ApiKey; readonly input: UpdateApiKeyInput };
export const serverFields = {
  name: 'name',
  expires_at: 'expiresAt',
  requests_per_minute: 'requestsPerMinute',
  tokens_per_minute: 'tokensPerMinute',
  monthly_cost_limit: 'monthlyCostLimit',
  allowed_cidrs: 'allowedCIDRs',
  max_concurrency: 'maxConcurrency',
  daily_cost_limit: 'dailyCostLimit',
  weekly_cost_limit: 'weeklyCostLimit',
  total_cost_limit: 'totalCostLimit',
  budget_duration: 'budgetDuration',
  enforcement_mode: 'enforcementMode',
  ...behaviorServerFields,
  priority: 'priority',
  max_priority: 'maxPriority',
  rotation_interval_days: 'rotationIntervalDays',
  auto_rotate: 'autoRotate',
  auto_rotate_overlap_seconds: 'autoRotateOverlapSeconds',
  allowed_toolsets: 'allowedToolsets',
  allowed_agents: 'allowedAgents',
  allowed_route_groups: 'allowedRouteGroups',
  allowed_routes: 'allowedRoutes',
  allow_all_routes: 'allowedRoutes',
  limit_template: 'limitTemplate',
  scopes: 'advanced',
  allow_provider_state: 'advanced',
  forbid_response_cache: 'advanced',
  response_metadata: 'advanced',
  budget_group_id: 'advanced',
  route_limits: 'advanced',
  model_limits: 'advanced',
  run_limits: 'advanced',
  end_user_source: 'advanced',
  end_user_policy: 'advanced',
  allowed_attribution_keys: 'advanced',
  required_attribution_keys: 'advanced',
  attribution_defaults: 'advanced'
} as const;

export type PolicyField = (typeof serverFields)[keyof typeof serverFields] | 'namedLimits';
export type ApiKeyPolicyResult = Validation<ApiKeyPolicyCommand, PolicyField>;

export function compileApiKeyPolicy(
  form: ApiKeyFormState,
  context: ApiKeyPolicyContext,
  incompleteExpiry = false
): ApiKeyPolicyResult {
  const editing = context.kind === 'update' ? context.key : null;
  const project = editing ? editing.project_id : form.projectId || null;
  const numericValue = (raw: string): number | undefined => {
    const trimmed = raw.trim();
    return trimmed ? Number(trimmed) : undefined;
  };
  const validated = validateApiKey({
    name: form.name,
    allowedCIDRs: form.allowedCIDRs,
    requestsPerMinute: numericValue(form.requestsPerMinute),
    tokensPerMinute: numericValue(form.tokensPerMinute),
    maxConcurrency: numericValue(form.maxConcurrency),
    dailyCostLimit: form.dailyCostLimit,
    monthlyCostLimit: form.monthlyCostLimit,
    weeklyCostLimit: form.weeklyCostLimit,
    totalCostLimit: form.totalCostLimit,
    budgetDuration: form.budgetDuration,
    expiresAt: expiryUnchanged(form, editing) ? undefined : form.expiresAt,
    priority: form.priority,
    maxPriority: form.maxPriority
  });
  const numericErrors = Object.fromEntries(
    (['requestsPerMinute', 'tokensPerMinute', 'maxConcurrency'] as const)
      .filter((field) => form[field].trim() && !Number.isSafeInteger(Number(form[field].trim())))
      .map((field) => [field, 'Use a positive whole number.'])
  );
  const restricted = Boolean(form.allowedRoutes.length || groupNames(form.allowedRouteGroups).length);
  const routeError =
    !form.allowAllRoutes && !restricted
      ? { allowedRoutes: 'Select routes or groups, or explicitly allow all routes.' }
      : {};
  const errors = {
    ...routeError,
    ...validated,
    ...numericErrors,
    ...behaviorErrors(form, form.enforcementMode, {
      hasBaseRate: Boolean(form.requestsPerMinute.trim() || form.tokensPerMinute.trim()),
      recurring: Boolean(
        form.dailyCostLimit.trim() ||
        form.weeklyCostLimit.trim() ||
        form.monthlyCostLimit.trim() ||
        (form.totalCostLimit.trim() && form.budgetDuration.trim())
      )
    }),
    ...(incompleteExpiry ? { expiresAt: INCOMPLETE_DATE_TIME } : {})
  };
  const limitTemplate = form.limitTemplate.trim();
  const limitTemplateError =
    limitTemplate && (!project || !validRouteSlug(limitTemplate))
      ? 'Choose a project and a valid limit template name.'
      : '';
  const routeGroupError = form.allowAllRoutes
    ? ''
    : groupNamesError(groupNames(form.allowedRouteGroups)) ||
      (groupNames(form.allowedRouteGroups).length && !project ? 'Route groups require a project-scoped key.' : '');
  const namedLimitOverflowError =
    form.routeLimits.length > namedLimitEditors.route.maxEntries
      ? `Use at most ${namedLimitEditors.route.maxEntries} ${namedLimitEditors.route.plural}.`
      : form.modelLimits.length > namedLimitEditors.model.maxEntries
        ? `Use at most ${namedLimitEditors.model.maxEntries} ${namedLimitEditors.model.plural}.`
        : '';
  const namedLimitError = namedLimitsError(form.routeLimits, 'route') || namedLimitsError(form.modelLimits, 'model');
  const advancedError =
    (form.endUserPolicy.enabled && !form.endUserSource
      ? 'Choose an identifier source before enabling end-user limits.'
      : '') ||
    policyError(form.endUserPolicy) ||
    attributionError(form.attributionPolicy) ||
    (form.scopes.length ? '' : 'Select at least one scope.') ||
    namedLimitOverflowError;
  const fieldErrors: FieldErrors<PolicyField> = {
    ...errors,
    ...rotationErrors(form),
    ...(limitTemplateError ? { limitTemplate: limitTemplateError } : {}),
    ...(routeGroupError ? { allowedRouteGroups: routeGroupError } : {}),
    ...(namedLimitError && !namedLimitOverflowError ? { namedLimits: namedLimitError } : {}),
    ...(advancedError ? { advanced: advancedError } : {})
  };
  if (Object.keys(fieldErrors).length) return { ok: false, fieldErrors };
  const input = buildApiKeyPolicyInput(form, editing);
  if (context.kind === 'create') return { ok: true, value: { kind: 'create', input } };
  const { project_id: _project, ...update } = input;
  void _project;
  return { ok: true, value: { kind: 'update', key: context.key, input: update } };
}
