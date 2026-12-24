<script lang="ts">
  import CommandSnippet from '#lib/components/CommandSnippet.svelte';
  import { untrack } from 'svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import Button from '#lib/components/Button.svelte';
  import ManagedLaunch from './ManagedLaunch.svelte';
  import LaunchForm from './LaunchForm.svelte';
  import { formatDate } from '#lib/format.js';
  import JsonField from '#lib/components/JsonField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { pairRunner, type ConnectToken } from './api.js';
  import { validatePair, type PairDraft, type RunnerSelection } from './drafts.js';

  let {
    selection,
    projectId,
    paired,
    managed,
    refresh,
    onClose
  }: {
    selection: RunnerSelection;
    projectId: string;
    paired: boolean;
    managed: boolean;
    refresh: () => Promise<unknown>;
    onClose: () => void;
  } = $props();
  const action = useMutation<keyof PairDraft>();
  let local = $state(untrack(() => !managed || (paired && selection.local)));
  let token = $state.raw<ConnectToken>();
  let launching = $state(false);
  const busy = $derived(action.busy || launching);
  const draft = $state<PairDraft>({ name: '', pairing: '', placement: 'paired' });
  const dirty = $derived(!token && (draft.name !== '' || draft.pairing !== ''));
  function finish() {
    void refresh();
    onClose();
  }
  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    const checked = validatePair(projectId, draft);
    if (!action.check(checked)) return focusFormError(form);
    const accepted = await action.submit(
      checked.value,
      pairRunner,
      () => {
        draft.name = '';
        draft.pairing = '';
        notify('Runner paired. Connect it to continue.');
        finish();
      },
      { serverFields: { name: 'name', pairing: 'pairing' } }
    );
    if (!accepted) await focusFormError(form);
  }
</script>

<FormDialog title="Add plugin account" placement="side" {busy} {dirty} canClose={() => !busy} {onClose}>
  {#snippet children(close)}
    <div class="stack">
      {#if token}
        <h3>Connect Local Computer</h3>
        <p>Run this once on your computer. Keep the code private. It expires {formatDate(token.expires_at)}.</p>
        <CommandSnippet
          ariaLabel="Copy connect command"
          value={`olp-runner connect --server ${location.origin} --code ${token.code}`}
        />
        <Button onclick={finish}>Done</Button>
      {:else}
        {#if managed && paired}
          <fieldset disabled={busy}>
            <SegmentedRadioGroup
              label="Run provider"
              name="placement"
              items={[
                { value: 'managed', label: 'Managed in OLP' },
                { value: 'paired', label: 'Connect Local Computer' }
              ]}
              value={local ? 'paired' : 'managed'}
              onChange={(value) => (local = value === 'paired')}
            />
          </fieldset>
        {:else}<h3>{local ? 'Connect Local Computer' : 'Managed in OLP'}</h3>{/if}
        {#if local}
          <fieldset disabled={action.busy}>
            <LaunchForm
              {projectId}
              initialBuild={selection.buildId}
              managed={false}
              bind:busy={launching}
              onLaunch={finish}
              onToken={(value) => {
                launching = false;
                token = value;
              }}
            />
          </fieldset>
          <p>
            Local pairing requires an explicit origin allowlist. Public HTTPS builds run only as managed containers.
          </p>
          <Advanced>
            <form class="stack" novalidate onsubmit={submit}>
              <fieldset class="stack" disabled={busy}>
                <legend>Manual pairing</legend>
                <CommandSnippet
                  ariaLabel="Copy pair command"
                  value="olp-runner pair --dir BUILD --account DIR --provider ID --placement paired"
                />
                <InputField
                  label="Manual account name"
                  required
                  maxlength={100}
                  bind:value={draft.name}
                  error={action.fieldErrors.name}
                />
                <JsonField
                  label="Public pairing JSON"
                  rootType="object"
                  required
                  rows={6}
                  autocomplete="off"
                  hint="Paste the pair output. Keep credentials and account files on the host."
                  template={'{\n  "build_digest": "",\n  "provider": "",\n  "placement": "paired",\n  "fingerprint": "",\n  "settings_digest": ""\n}'}
                  bind:value={draft.pairing}
                  error={action.fieldErrors.pairing}
                />
              </fieldset>
              <FormErrorSummary message={action.error} />
              <FormActions submit="Pair runner" busyLabel="Pairing…" busy={action.busy} onCancel={close} />
            </form>
          </Advanced>
        {:else}
          <ManagedLaunch {projectId} initialBuild={selection.buildId} bind:busy={launching} onLaunch={finish} />
        {/if}
      {/if}
    </div>
  {/snippet}
</FormDialog>
