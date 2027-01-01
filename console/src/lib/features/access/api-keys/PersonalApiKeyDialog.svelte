<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { apiKeyKeys } from '#lib/domain/api-keys/api.js';
  import { projectQueries, type ProjectMembership, type SelfServiceKeysPolicy } from '#lib/domain/projects/api.js';
  import { overviewKeys } from '#lib/features/overview/api.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { createPersonalApiKey, type ApiKeySecret, type CreatePersonalApiKeyInput } from './api';
  import ApiKeyRotationFields from './ApiKeyRotationFields.svelte';
  import { rotationErrors, rotationInput } from './apiKeyPolicy.js';
  import type { ConnectionPolicy } from './connectionExample';

  type MembershipsQuery = {
    data?: ProjectMembership[];
    isPending: boolean;
    isError: boolean;
    isFetching?: boolean;
    error: unknown;
    refetch: () => Promise<unknown>;
  };

  let {
    memberships,
    onClose,
    onCreated
  }: {
    memberships: MembershipsQuery;
    onClose: () => void;
    onCreated: (secret: ApiKeySecret, policy: ConnectionPolicy) => void;
  } = $props();

  const queryClient = useQueryClient();
  const mutation = useMutation<
    | 'project_id'
    | 'name'
    | 'daily_cost_limit'
    | 'weekly_cost_limit'
    | 'monthly_cost_limit'
    | 'allowed_routes'
    | 'allowed_route_groups'
    | 'allow_all_routes'
    | 'expires_at'
    | 'rotation_interval_days'
    | 'auto_rotate_overlap_seconds'
  >();

  let selectedProjectId = $state('');
  let name = $state('');
  let dailyCostLimit = $state('');
  let weeklyCostLimit = $state('');
  let monthlyCostLimit = $state('');
  let allowedRoutes = $state('');
  let allowedRouteGroups = $state('');
  let allowAllRoutes = $state(false);
  let expiresAt = $state('');
  let rotation = $state({ rotationIntervalDays: '', autoRotate: false, autoRotateOverlapSeconds: '' });

  const projects = $derived(memberships.data ?? []);

  function resetProjectScopedState() {
    allowAllRoutes = false;
    allowedRoutes = '';
    allowedRouteGroups = '';
    mutation.reset();
  }

  $effect(() => {
    if (projects.length === 0) {
      if (selectedProjectId) selectedProjectId = '';
      return;
    }
    if (!selectedProjectId || !projects.some((project) => project.id === selectedProjectId)) {
      selectedProjectId = projects[0].id;
    }
  });

  let previousProjectId = '';
  $effect(() => {
    const current = selectedProjectId;
    if (previousProjectId && current !== previousProjectId) {
      resetProjectScopedState();
    }
    previousProjectId = current;
  });

  const projectOptions = $derived(projects.map((project) => ({ value: project.id, label: project.name })));

  const guardrailQuery = createQuery(() => ({
    ...projectQueries.selfServiceKeysPolicy(selectedProjectId),
    enabled: Boolean(selectedProjectId),
    notifyOnChangeProps: 'all'
  }));

  const policy = $derived<SelfServiceKeysPolicy | null>(guardrailQuery.data?.policy ?? null);
  const enabled = $derived(Boolean(policy?.enabled));

  $effect(() => {
    if (policy && !policy.allow_all_routes && allowAllRoutes) {
      allowAllRoutes = false;
    }
  });
  const dirty = $derived(
    Boolean(
      name.trim() ||
      dailyCostLimit.trim() ||
      weeklyCostLimit.trim() ||
      monthlyCostLimit.trim() ||
      allowedRoutes.trim() ||
      allowedRouteGroups.trim() ||
      allowAllRoutes ||
      expiresAt.trim() ||
      rotation.rotationIntervalDays.trim() ||
      rotation.autoRotate
    )
  );

  function parseList(raw: string): string[] {
    return raw
      .split(',')
      .map((item) => item.trim())
      .filter(Boolean);
  }

  function formatCeilingSummary(guardrail: SelfServiceKeysPolicy): string[] {
    const lines: string[] = [];
    if (guardrail.daily_cost_limit) lines.push(`Daily cost cap: $${guardrail.daily_cost_limit}`);
    if (guardrail.weekly_cost_limit) lines.push(`Weekly cost cap: $${guardrail.weekly_cost_limit}`);
    if (guardrail.monthly_cost_limit) lines.push(`Monthly cost cap: $${guardrail.monthly_cost_limit}`);
    if (guardrail.allowed_routes?.length) lines.push(`Allowed routes: ${guardrail.allowed_routes.join(', ')}`);
    if (guardrail.allowed_route_groups?.length) {
      lines.push(`Allowed route groups: ${guardrail.allowed_route_groups.join(', ')}`);
    }
    if (guardrail.allow_all_routes) lines.push('All project routes permitted');
    if (guardrail.max_expiry_days != null) lines.push(`Max expiry: ${guardrail.max_expiry_days} days`);
    if (guardrail.max_active_keys_per_user != null) {
      lines.push(`Max active personal keys: ${guardrail.max_active_keys_per_user}`);
    }
    return lines;
  }

  const ceilingLines = $derived(policy ? formatCeilingSummary(policy) : []);

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    if (
      mutation.busy ||
      !selectedProjectId ||
      !enabled ||
      memberships.isPending ||
      memberships.isError ||
      guardrailQuery.isPending ||
      guardrailQuery.isError
    ) {
      return;
    }

    const trimmedName = name.trim();
    if (!trimmedName) {
      mutation.check({ ok: false, fieldErrors: { name: 'Enter a name for this personal API key.' } });
      return;
    }

    const effectiveAllowAllRoutes = Boolean(policy?.allow_all_routes && allowAllRoutes);
    const routes = effectiveAllowAllRoutes ? [] : parseList(allowedRoutes);
    const groups =
      effectiveAllowAllRoutes || !policy?.allowed_route_groups?.length ? [] : parseList(allowedRouteGroups);
    let isoExpiry: string | null = null;
    if (expiresAt.trim()) {
      const parsed = new Date(expiresAt);
      if (Number.isNaN(parsed.getTime())) {
        mutation.check({ ok: false, fieldErrors: { expires_at: 'Enter a valid expiration date.' } });
        return;
      }
      isoExpiry = parsed.toISOString();
    } else if (policy?.max_expiry_days != null) {
      mutation.check({
        ok: false,
        fieldErrors: { expires_at: `Select an expiration date within ${policy.max_expiry_days} days.` }
      });
      return;
    }

    const invalidRotation = rotationErrors(rotation);
    if (Object.keys(invalidRotation).length) {
      mutation.check({
        ok: false,
        fieldErrors: {
          rotation_interval_days: invalidRotation.rotationIntervalDays,
          auto_rotate_overlap_seconds: invalidRotation.autoRotateOverlapSeconds
        }
      });
      return;
    }

    const payload: CreatePersonalApiKeyInput = {
      name: trimmedName,
      project_id: selectedProjectId,
      daily_cost_limit: dailyCostLimit.trim() || null,
      weekly_cost_limit: weeklyCostLimit.trim() || null,
      monthly_cost_limit: monthlyCostLimit.trim() || null,
      allowed_routes: routes,
      allowed_route_groups: groups,
      allow_all_routes: effectiveAllowAllRoutes,
      expires_at: isoExpiry,
      ...rotationInput(rotation)
    };

    await mutation.submit(
      payload,
      (input, requestId) => createPersonalApiKey(input, requestId),
      async (secret) => {
        await queryClient.invalidateQueries({ queryKey: apiKeyKeys.root });
        await queryClient.invalidateQueries({ queryKey: overviewKeys.root });
        const effectiveRoutes =
          routes.length > 0 || groups.length > 0 || effectiveAllowAllRoutes ? routes : (policy?.allowed_routes ?? []);
        const effectiveGroups =
          routes.length > 0 || groups.length > 0 || effectiveAllowAllRoutes
            ? groups
            : (policy?.allowed_route_groups ?? []);
        onCreated(secret, {
          project_id: selectedProjectId,
          scopes: ['inference', 'models_read'],
          allowed_routes: effectiveRoutes,
          allowed_route_groups: effectiveGroups
        });
      },
      {
        key: 'create-personal-key',
        serverFields: {
          project_id: 'project_id',
          name: 'name',
          daily_cost_limit: 'daily_cost_limit',
          weekly_cost_limit: 'weekly_cost_limit',
          monthly_cost_limit: 'monthly_cost_limit',
          allowed_routes: 'allowed_routes',
          allowed_route_groups: 'allowed_route_groups',
          allow_all_routes: 'allow_all_routes',
          expires_at: 'expires_at',
          rotation_interval_days: 'rotation_interval_days',
          auto_rotate_overlap_seconds: 'auto_rotate_overlap_seconds'
        }
      }
    );
  }
</script>

<FormDialog
  title="New personal API key"
  description="Create a personal inference key bounded by your project's self-service guardrails."
  {dirty}
  busy={mutation.busy}
  {onClose}
>
  {#snippet children(close)}
    <form class="personal-form stack" onsubmit={submit}>
      <QueryView query={memberships} loading="Loading projects…" compact emptyWhen={projects.length === 0}>
        {#snippet empty()}
          <Callout tone="info">
            You are not assigned to any projects yet. Ask a project manager to add you to a project with self-service
            API keys enabled.
          </Callout>
        {/snippet}

        <SelectField
          label="Project"
          bind:value={selectedProjectId}
          options={projectOptions}
          disabled={mutation.busy}
          onchange={resetProjectScopedState}
          error={mutation.fieldErrors.project_id}
        />

        {#if guardrailQuery.isPending}
          <Skeleton label="Loading project self-service guardrails" />
        {:else if guardrailQuery.isError}
          <QueryError query={guardrailQuery} />
          <p class="muted">
            {projects.length > 1
              ? 'Switch to another project above or retry to load guardrails.'
              : 'Retry to load guardrails.'}
          </p>
        {:else if !enabled}
          <Callout tone="info">
            Personal self-service API keys are disabled for this project. Ask a project manager to enable self-service
            keys or issue a key for you.
          </Callout>
        {:else}
          <section class="guardrail-summary" aria-label="Project self-service guardrails">
            <strong>Project guardrails</strong>
            {#if ceilingLines.length > 0}
              <ul>
                {#each ceilingLines as line (line)}
                  <li>{line}</li>
                {/each}
              </ul>
            {:else}
              <p class="muted">No additional cost or expiry ceilings configured.</p>
            {/if}
            <p class="muted">
              Need higher spend limits or additional routes? Contact a project manager to request elevated access.
            </p>
          </section>

          <fieldset class="stack" disabled={mutation.busy}>
            <InputField
              label="Key name"
              data-autofocus
              bind:value={name}
              maxlength={100}
              required
              placeholder="e.g. local-dev"
              error={mutation.fieldErrors.name}
            />

            <div class="grid">
              <InputField
                label="Daily cost limit (optional)"
                bind:value={dailyCostLimit}
                inputmode="decimal"
                placeholder={policy?.default_daily_cost_limit ?? policy?.daily_cost_limit ?? 'Uncapped'}
                hint={policy?.daily_cost_limit ? `Max $${policy.daily_cost_limit}` : undefined}
                error={mutation.fieldErrors.daily_cost_limit}
              />
              <InputField
                label="Weekly cost limit (optional)"
                bind:value={weeklyCostLimit}
                inputmode="decimal"
                placeholder={policy?.default_weekly_cost_limit ?? policy?.weekly_cost_limit ?? 'Uncapped'}
                hint={policy?.weekly_cost_limit ? `Max $${policy.weekly_cost_limit}` : undefined}
                error={mutation.fieldErrors.weekly_cost_limit}
              />
              <InputField
                label="Monthly cost limit (optional)"
                bind:value={monthlyCostLimit}
                inputmode="decimal"
                placeholder={policy?.default_monthly_cost_limit ?? policy?.monthly_cost_limit ?? 'Uncapped'}
                hint={policy?.monthly_cost_limit ? `Max $${policy.monthly_cost_limit}` : undefined}
                error={mutation.fieldErrors.monthly_cost_limit}
              />
            </div>

            {#if policy?.allow_all_routes}
              <CheckField bind:checked={allowAllRoutes} label="Allow all project routes" />
            {/if}

            {#if !policy?.allow_all_routes || !allowAllRoutes}
              <InputField
                label="Allowed routes (optional)"
                bind:value={allowedRoutes}
                placeholder={policy?.allowed_routes?.join(', ') || 'route-slug'}
                hint={policy?.allowed_routes?.length
                  ? `Leave blank to use all allowed routes (${policy.allowed_routes.join(', ')}).`
                  : 'Comma-separated route slugs.'}
                error={mutation.fieldErrors.allowed_routes}
              />
              {#if policy?.allowed_route_groups?.length}
                <InputField
                  label="Allowed route groups (optional)"
                  bind:value={allowedRouteGroups}
                  placeholder={policy.allowed_route_groups.join(', ')}
                  hint={`Allowed groups: ${policy.allowed_route_groups.join(', ')}`}
                  error={mutation.fieldErrors.allowed_route_groups}
                />
              {/if}
            {/if}

            <InputField
              label={policy?.max_expiry_days != null ? 'Expires at' : 'Expires at (optional)'}
              type="datetime-local"
              bind:value={expiresAt}
              required={policy?.max_expiry_days != null}
              hint={policy?.max_expiry_days != null
                ? `Required; must be within ${policy.max_expiry_days} days.`
                : 'Optional expiration timestamp.'}
              error={mutation.fieldErrors.expires_at}
            />

            <ApiKeyRotationFields
              bind:form={rotation}
              intervalError={mutation.fieldErrors.rotation_interval_days}
              overlapError={mutation.fieldErrors.auto_rotate_overlap_seconds}
            />
          </fieldset>
        {/if}
      </QueryView>

      <FormErrorSummary message={mutation.error} />

      <div class="form-actions">
        <Button onclick={close} disabled={mutation.busy}>Cancel</Button>
        <Button
          variant="primary"
          type="submit"
          disabled={mutation.busy ||
            !enabled ||
            !selectedProjectId ||
            memberships.isPending ||
            memberships.isError ||
            guardrailQuery.isPending ||
            guardrailQuery.isError}
          busy={mutation.busy}
        >
          {mutation.busy ? 'Creating…' : 'Create personal key'}
        </Button>
      </div>
    </form>
  {/snippet}
</FormDialog>

<style>
  .personal-form .form-actions {
    justify-content: flex-end;
  }

  .guardrail-summary {
    padding: 0.75rem 1rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface-subtle);
    font-size: var(--text-caption);
  }

  .guardrail-summary ul {
    margin: 0.4rem 0;
    padding-left: 1.25rem;
  }

  .grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(11rem, 1fr));
    gap: 0.75rem;
  }
</style>
