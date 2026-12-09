<script lang="ts">
  import QueryError from '#lib/components/QueryError.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import NamedLimitFields from '#lib/features/budgets/NamedLimitFields.svelte';
  import AttributionFields from '../attribution/AttributionFields.svelte';
  import PolicyFields from '../end-users/PolicyFields.svelte';
  import type { ApiKeyFormState, EndUserSource } from './apiKeyPolicy.js';
  import type { ActiveRoute } from '#lib/domain/routes/api.js';
  import type { components } from '#lib/management/schema.js';

  let {
    form = $bindable(),
    errors,
    canManage,
    busy,
    publicationBlocked,
    routes,
    toggle,
    touch
  }: {
    form: ApiKeyFormState;
    errors: Record<string, string>;
    canManage: boolean;
    busy: string;
    publicationBlocked: boolean;
    routes: {
      isPending: boolean;
      isError: boolean;
      error: unknown;
      data?: ActiveRoute[];
      refetch: () => Promise<unknown>;
    };
    toggle: (list: string[], value: string, checked: boolean) => string[];
    touch: () => void;
  } = $props();

  const scopeLabels: Record<components['schemas']['WorkloadMapping']['scopes'][number], string> = {
    inference: 'Inference requests',
    models_read: 'Model listing',
    guardrails: 'Guardrail evaluation',
    tools: 'Toolset access',
    agents: 'Agent access',
    traces_write: 'Trace ingestion',
    delegate: 'Delegation consent'
  };
  const endUserSourceLabels: Record<EndUserSource, string> = {
    header: 'X-OLP-End-User header',
    native: 'Native JSON field'
  };
</script>

<section aria-labelledby="scope-heading">
  <h2 id="scope-heading">What this key can reach</h2>
  <fieldset class="checks">
    <legend> Scopes </legend>{#each Object.entries(scopeLabels) as scope (scope[0])}<CheckField
        checked={form.scopes.includes(scope[0])}
        disabled={!canManage}
        onchange={(event) => (form.scopes = toggle(form.scopes, scope[0], event.currentTarget.checked))}
        label={scope[1]}
      />{/each}
  </fieldset>
  <fieldset class="checks routes">
    <legend>Routes</legend>
    <p class="section-help">Leave every route unchecked to allow all current and future routes.</p>
    {#if routes.isPending}<Skeleton label="Loading routes…" rows={2} />{:else if routes.isError}<QueryError
        query={routes}
        message="Routes are unavailable, so route restrictions cannot be reviewed."
      />{:else}{#each routes.data ?? [] as route (route.id)}<CheckField
          checked={form.allowedRoutes.includes(route.slug)}
          disabled={!canManage}
          onchange={(event) =>
            (form.allowedRoutes = toggle(form.allowedRoutes, route.slug, event.currentTarget.checked))}
        >
          <code>{route.slug}</code>
        </CheckField>
      {/each}{#if !routes.data?.length}
        <span>No routes are configured yet.</span>
      {/if}
    {/if}
  </fieldset>
  <Advanced label="Advanced access rules" open={Boolean(errors.allowedCIDRs)}>
    <div class="advanced-fields">
      <InputField
        label="Allowed published toolset UUIDs"
        bind:value={form.allowedToolsets}
        disabled={!canManage}
        hint="Comma-separated; an empty list denies all toolsets. Route groups grant no tool access."
      />
      <InputField
        label="Allowed published agent UUIDs"
        bind:value={form.allowedAgents}
        disabled={!canManage}
        hint="Comma-separated; an empty list denies all agents."
      />
      <fieldset class="checks">
        <legend>Provider state</legend>
        <CheckField
          bind:checked={form.allowProviderState}
          disabled={!canManage}
          label="Allow provider-retained state"
        />
        <p class="section-help">
          Permits stored Responses, previous_response_id chains, and lifecycle access. Provider state may retain user
          content at the upstream provider.
        </p>
      </fieldset>
      <fieldset class="checks">
        <legend>Response metadata</legend>
        <CheckField
          bind:checked={form.forbidResponseCache}
          disabled={!canManage}
          label="Forbid response caching for this key"
        />
        <CheckField bind:checked={form.responseMetadata} disabled={!canManage} label="Add gateway metadata headers" />
        <p class="section-help">
          Adds X-OLP-Attempts, X-OLP-Route-Revision, X-OLP-Provider and X-OLP-Cost to inference responses. The gateway
          names the serving provider only with this opt-in; an upstream's own error message is relayed as it is.
        </p>
      </fieldset>
      <fieldset class="checks">
        <legend>End-user identity</legend>
        <SelectField
          label="Identifier source"
          full
          bind:value={form.endUserSource}
          disabled={!canManage}
          placeholder="Not required"
          options={Object.entries(endUserSourceLabels).map(([value, label]) => ({ value, label }))}
          hint="Requires a machine token of up to 128 characters. Native fields are OpenAI safety_identifier (preferred) or user, and Anthropic metadata.user_id. Other surfaces require the header. Reports retain only a project-scoped digest; the header is never sent upstream."
        />
      </fieldset>
      <PolicyFields
        bind:form={form.endUserPolicy}
        prefix="key-end-user"
        disabled={!canManage || Boolean(busy) || publicationBlocked}
      />
      <div class="form-field full">
        <label for="key-allowed-cidrs">Allowed client networks</label>
        <textarea
          id="key-allowed-cidrs"
          rows="3"
          bind:value={form.allowedCIDRs}
          disabled={!canManage || Boolean(busy)}
          aria-invalid={!!errors.allowedCIDRs}
          aria-describedby={errors.allowedCIDRs
            ? 'key-allowed-cidrs-help key-allowed-cidrs-error'
            : 'key-allowed-cidrs-help'}
          placeholder="192.0.2.0/24
    2001:db8::/32"></textarea>
        <small id="key-allowed-cidrs-help">
          One IPv4 or IPv6 CIDR range per line. Leave empty to allow any client address. Forwarded addresses are
          accepted only through configured trusted proxies.
        </small>
        {#if errors.allowedCIDRs}<p id="key-allowed-cidrs-error" class="field-error" role="alert">
            {errors.allowedCIDRs}
          </p>{/if}
      </div>
      <InputField
        label="Allowed route groups"
        full
        bind:value={form.allowedRouteGroups}
        disabled={!canManage || Boolean(busy)}
        hint="Existing group names in the selected project, separated by commas. Explicit routes and group members are combined. Both lists empty allow every route in the project; an empty or missing referenced group grants nothing."
      />
      <InputField
        label="Rotation reminder interval (days)"
        full
        inputmode="numeric"
        bind:value={form.rotationIntervalDays}
        placeholder="No scheduled reminder"
        disabled={!canManage || Boolean(busy)}
        hint="Declare 1–3650 days from creation or the last rotation. Subscribe to key.expiring in Notifications to receive reminders. Secrets rotate only when explicitly requested."
      />
      <InputField
        label="Limit template"
        full
        bind:value={form.limitTemplate}
        maxlength={100}
        disabled={!canManage || Boolean(busy)}
        hint="Optional template in this key’s project. The stricter template or inline limit applies. Manage templates in Project policies."
      />
      <NamedLimitFields
        kind="route"
        bind:form={form.routeLimits}
        disabled={!canManage || Boolean(busy) || publicationBlocked}
      />
      <AttributionFields bind:form={form.attributionPolicy} disabled={!canManage || Boolean(busy)} />
      <fieldset class="checks">
        <legend>Allowed attribution keys</legend>
        <p>
          Callers may attach short machine-token labels under these keys in the X-OLP-Attribution header. Leave blank to
          reject every label.
        </p>
        <label for="allowed-attribution-keys"> Attribution keys (comma separated) </label>
        <input
          id="allowed-attribution-keys"
          value={form.allowedAttributionKeys.join(', ')}
          disabled={!canManage}
          placeholder="team, env"
          onchange={(event) => {
            form.allowedAttributionKeys = [
              ...new Set(
                event.currentTarget.value
                  .split(',')
                  .map((key) => key.trim())
                  .filter(Boolean)
              )
            ];
            touch();
          }}
        />
      </fieldset>
    </div>
  </Advanced>
</section>

<style>
  .advanced-fields {
    display: grid;
    gap: 1.25rem;
  }

  .checks {
    display: flex;
    flex-wrap: wrap;
    gap: 0.25rem 1.25rem;
  }

  .checks legend {
    width: 100%;
    margin-bottom: 0.5rem;
    font-weight: 500;
  }

  .checks :global(label) {
    min-height: var(--control-height);
  }

  .checks.routes {
    display: grid;
  }

  code {
    font-size: var(--text-caption);
  }
</style>
