<script lang="ts">
  import FormActions from '#lib/components/FormActions.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { installPlugin } from './api.js';
  import { pluginTitle, validateModule } from './pluginIndex.js';
  let { installed }: { installed: () => void } = $props();
  const action = useAction<'module'>();
  let file = $state<File>();
  async function install(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    const checked = validateModule(file);
    if (!action.check(checked)) return focusFormError(form);
    const ok = await action.run(
      () => installPlugin(checked.value),
      ({ plugin, created }) => {
        notify(
          created
            ? `Installed ${pluginTitle(plugin)}. Review its origins before use.`
            : `${pluginTitle(plugin)} is already installed.`
        );
        installed();
      },
      { serverFields: { module: 'module' } }
    );
    if (!ok) await focusFormError(form);
  }
</script>

<form class="stack" novalidate onsubmit={install}>
  <fieldset disabled={action.busy}>
    <FormField label="Plugin module (.wasm)" error={action.fieldErrors.module}>
      {#snippet control(attrs)}<input
          {...attrs}
          type="file"
          accept=".wasm,application/wasm"
          onchange={(e) => (file = e.currentTarget.files?.[0])}
        />{/snippet}
    </FormField>
  </fieldset>
  <FormErrorSummary message={action.error} />
  <FormActions submit="Install plugin" busy={action.busy} busyLabel="Installing…" />
</form>
