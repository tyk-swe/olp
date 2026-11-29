<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import type { RouteDraftEditorState } from './routeDraftEditor.svelte';
  import { fidelityOptions, type FidelityMode } from './routeFidelity';
  let { editor }: { editor: RouteDraftEditorState } = $props();
  const mode = $derived<FidelityMode>(editor.fidelity.mode ?? 'strict');
  const saved = $derived(editor.draft.data?.fidelity?.mode);
  const changed = $derived(
    !editor.isNew && saved !== undefined && mode !== saved
  );
  function change(value: string) {
    editor.fidelity = { mode: value as FidelityMode };
    editor.touch();
  }
</script>

<section class="card stack-card" aria-labelledby="route-fidelity-heading">
  <h2 id="route-fidelity-heading">Route fidelity</h2>
  <div class="form-field">
    <label for="route-fidelity">Fidelity mode</label>
    <select
      id="route-fidelity"
      value={mode}
      disabled={!editor.canManage || Boolean(editor.busy)}
      onchange={(event) => change(event.currentTarget.value)}
      aria-describedby="route-fidelity-help"
    >
      {#each fidelityOptions as option (option.value)}<option
          value={option.value}
        >
          {option.label}
        </option>{/each}
    </select>
    <small id="route-fidelity-help">
      Routes are strict unless you declare them transformed. Native identity and
      qualified translation describe individual plans.
    </small>
  </div>
  {#if changed}<div role="status">
      <Callout tone="warning">
        Draft fidelity changes from {saved} to {mode}. Activation publishes the
        change as a new revision of this route.
      </Callout>
    </div>{/if}
  {#if mode === 'strict'}<p class="section-help">
      Strict targets require versioned provider profiles and qualified
      operations and clients. Redaction is incompatible with this contract.
    </p>{:else}<p class="section-help">
      Transformed routes may translate between dialects, redact content and use
      providers without a profile.
    </p>{/if}
</section>
