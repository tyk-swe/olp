<script lang="ts">
  import { onDestroy } from 'svelte';
  import { mfaPrompt } from '#lib/session/mfaPrompt.svelte.js';

  async function loadPrompt() {
    const [dialog, flow] = await Promise.all([
      import('#lib/components/SecretDialog.svelte'),
      import('./MFAFlow.svelte')
    ]);
    return { SecretDialog: dialog.default, MFAFlow: flow.default };
  }

  function cancel() {
    mfaPrompt.current?.finish(undefined, new Error('Verification was cancelled.'));
  }
  onDestroy(cancel);
</script>

{#if mfaPrompt.current}
  {#key mfaPrompt.current.id}
    {@const prompt = mfaPrompt.current}
    {@const loading = loadPrompt().catch(() =>
      prompt.finish(undefined, new Error('Verification could not be loaded.'))
    )}
    {#await loading then components}
      {#if components}
        <components.SecretDialog
          title="Multi-factor authentication"
          description="Complete verification to continue. Authentication challenges and recovery codes stay in this window."
          onClose={() => prompt.finish(undefined, new Error('Verification was cancelled.'))}
        >
          <components.MFAFlow request={prompt} onComplete={(result) => prompt.finish(result)} />
        </components.SecretDialog>
      {/if}
    {/await}
  {/key}
{/if}
