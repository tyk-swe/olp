<script lang="ts">
  import { useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { setCodeAccountDrain, type CodeAccount } from '#lib/features/code-mode/api.js';
  import { codeKeys } from '#lib/features/code-mode/api.js';

  let { account, disabled }: { account: CodeAccount; disabled: boolean } = $props();
  const client = useQueryClient();
  const refresh = () => client.invalidateQueries({ queryKey: codeKeys.root });
  const action = useAction(refresh);

  async function toggleDrain() {
    const target = { id: account.id, etag: account.etag };
    const draining = !account.draining;
    if (!disabled) {
      await action.run(() => setCodeAccountDrain(target, draining), refresh);
    }
  }
</script>

<Button small busy={action.busy} {disabled} onclick={toggleDrain}>
  {account.draining ? 'Resume' : 'Stop new conversations'}
</Button>
<FormErrorSummary message={action.error} />
