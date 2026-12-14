<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import type { RouteDraftEditorState } from './routeDraftEditor.svelte.js';
  import { fidelityOptions, type FidelityMode } from './routeFidelity.js';
  let { editor }: { editor: RouteDraftEditorState } = $props();
  const mode = $derived<FidelityMode>(editor.fidelity.mode ?? 'strict');
  const saved = $derived(editor.draft.data?.fidelity?.mode);
  const changed = $derived(!editor.isNew && saved !== undefined && mode !== saved);
  function change(value: string) {
    editor.fidelity = { mode: value as FidelityMode };
    editor.touch();
  }
</script>

<section class="card stack-card" aria-labelledby="route-fidelity-heading">
  <h2 id="route-fidelity-heading">Route fidelity</h2>
  <SelectField
    label="Fidelity mode"
    value={mode}
    disabled={!editor.canManage || Boolean(editor.busy)}
    onchange={(event) => change(event.currentTarget.value)}
    options={fidelityOptions}
  />
  {#if changed}<div role="status">
      <Callout tone="warning">
        Draft fidelity changes from {saved} to {mode}. Activation publishes the change as a new revision of this route.
      </Callout>
    </div>{/if}
</section>
