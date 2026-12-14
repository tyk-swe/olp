<script lang="ts">
  import CommandSnippet from '#lib/components/CommandSnippet.svelte';
  import { untrack } from 'svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { pairRunner, type Pair } from './api.js';
  import { validatePair, type PairDraft } from './drafts.js';

  let {
    projectId,
    paired,
    managed,
    refresh,
    onClose
  }: { projectId: string; paired: boolean; managed: boolean; refresh: () => Promise<unknown>; onClose: () => void } =
    $props();
  const action = useMutation<keyof PairDraft>();
  const placementOptions: Record<Pair['pairing']['placement'], string> = {
    paired: 'Paired · terminal',
    managed: 'Managed · console'
  };
  const draft = $state<PairDraft>({ name: '', pairing: '', placement: untrack(() => (paired ? 'paired' : 'managed')) });

  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    const checked = validatePair(projectId, draft);
    if (!action.check(checked)) return focusFormError(form);
    const accepted = await action.submit(
      checked.value,
      pairRunner,
      () => {
        notify('Runner paired. Connect it to continue.');
        void refresh();
        onClose();
      },
      { serverFields: { name: 'name', pairing: 'pairing' } }
    );
    if (!accepted) await focusFormError(form);
  }
</script>

<Dialog title="Pair runner" placement="side" busy={action.busy} canClose={() => !action.busy} {onClose}>
  {#snippet children(close)}
    <form class="stack" novalidate onsubmit={submit}>
      <fieldset class="stack" disabled={action.busy}>
        <legend>Stage the provider</legend>
        <p>
          On the runner host, replace PACKAGE with the community package name and BUILD with a new directory. For a
          local plugin, replace <code>community:PACKAGE</code> with its path. Add <code>--pi</code> for Pi support. Ask an
          administrator to approve the printed manifest under Plugins.
        </p>
        <CommandSnippet
          ariaLabel="Copy stage command"
          value="olp-runner stage --source community:PACKAGE --dir BUILD"
        />
        {#if paired && managed}
          <SelectField label="Sign-in location" bind:value={draft.placement} options={placementOptions} />
        {/if}
        <h3>Create the account directory</h3>
        <p>
          Use the approved provider ID and a new private directory for DIR. {draft.placement === 'paired'
            ? 'After pairing, use the terminal to sign in.'
            : 'After connecting, sign in here.'}
        </p>
        <CommandSnippet
          ariaLabel="Copy pair command"
          value={`olp-runner pair --dir BUILD --account DIR --provider ID --placement ${draft.placement}`}
        />
        <InputField
          label="Account name"
          required
          maxlength={100}
          bind:value={draft.name}
          error={action.fieldErrors.name}
        />
        <TextareaField
          label="Public pairing JSON"
          required
          rows={6}
          spellcheck={false}
          autocomplete="off"
          hint="Paste the output of pair. Keep account files and credentials on the host."
          bind:value={draft.pairing}
          error={action.fieldErrors.pairing}
        />
      </fieldset>
      <FormErrorSummary message={action.error} />
      <FormActions submit="Pair runner" busyLabel="Pairing…" busy={action.busy} onCancel={close} />
    </form>
  {/snippet}
</Dialog>
