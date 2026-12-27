<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Dialog from '#lib/components/Dialog.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import { guardrailKeys, guardrailQueries } from '#lib/domain/guardrails/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import GuardrailEvaluation from './GuardrailEvaluation.svelte';
  import GuardrailPreview from './GuardrailPreview.svelte';
  import { listPolicies } from './api';
  import { combinedQuery } from './combinedQuery';

  export type TestDrawerMode = 'preview' | 'try';

  let {
    mode = $bindable<TestDrawerMode>('preview'),
    canPreview,
    canTry,
    initialRouteId = '',
    initialKeyId = '',
    initialProjectId = '',
    initialPolicyRevisionId = '',
    onClose
  }: {
    mode?: TestDrawerMode;
    canPreview: boolean;
    canTry: boolean;
    initialRouteId?: string;
    initialKeyId?: string;
    initialProjectId?: string;
    initialPolicyRevisionId?: string;
    onClose: () => void;
  } = $props();

  const access = useRole();
  const canReadDefinitions = $derived(access.allows('GET /api/v1/guardrails'));
  const canReadPolicies = $derived(access.allows('GET /api/v1/guardrail-policies'));

  const definitions = createQuery(() => ({ ...guardrailQueries.definitions(), enabled: canReadDefinitions }));
  const policies = createQuery(() => ({
    queryKey: guardrailKeys.policies(),
    queryFn: ({ signal }) => listPolicies(signal),
    enabled: canReadPolicies
  }));

  const availableModes = $derived([
    ...(canPreview ? [{ value: 'preview', label: 'Preview serving order' }] : []),
    ...(canTry ? [{ value: 'try', label: 'Try a policy' }] : [])
  ]);

  const activeMode = $derived<TestDrawerMode>(mode === 'try' && canTry ? 'try' : canPreview ? 'preview' : 'try');

  const tryInventory = $derived(
    combinedQuery([...(canReadDefinitions ? [definitions] : []), ...(canReadPolicies ? [policies] : [])])
  );
</script>

<Dialog title="Test guardrails" placement="side" size="wide" {onClose}>
  <div class="drawer-body">
    {#if availableModes.length > 1}
      <div class="mode-switcher">
        <SegmentedRadioGroup
          label="Test mode"
          hideLabel
          name="guardrail-test-mode"
          value={activeMode}
          items={availableModes}
          onChange={(value) => {
            mode = value as TestDrawerMode;
          }}
        />
      </div>
    {/if}

    {#if activeMode === 'preview'}
      {#key `${initialRouteId}:${initialKeyId}:${initialProjectId}`}
        <GuardrailPreview
          compact
          definitions={definitions.data}
          policies={policies.data?.items}
          {initialRouteId}
          {initialKeyId}
          {initialProjectId}
        />
      {/key}
    {:else}
      <QueryView
        query={tryInventory}
        loading="Loading checks and policies…"
        errorTitle="Guardrails didn’t load"
        keepOnRefreshError
      >
        {#key initialPolicyRevisionId}
          <GuardrailEvaluation
            compact
            definitions={definitions.data ?? []}
            policies={policies.data?.items ?? []}
            canEvaluate={canTry}
            {initialPolicyRevisionId}
          />
        {/key}
      </QueryView>
    {/if}
  </div>
</Dialog>

<style>
  .drawer-body {
    display: grid;
    gap: 1.25rem;
  }

  .mode-switcher {
    display: flex;
  }
</style>
