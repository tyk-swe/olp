<script lang="ts">
  import type { CodeAccount, CodePool, CodeRoute } from '#lib/features/code-mode/api.js';
  import type { CodeEditing, PaidTargetOption } from './presentation';
  import AccountEditor from '#lib/features/code-mode/accounts/AccountEditor.svelte';
  import BudgetEditor from './BudgetEditor.svelte';
  import PoolEditor from './PoolEditor.svelte';
  import RouteEditor from '#lib/features/code-mode/routes/RouteEditor.svelte';

  let {
    editing,
    projectId,
    accounts,
    pools,
    providers,
    routes,
    allowed,
    onDraftChange,
    onBusyChange,
    onSaved,
    onCancel
  }: {
    editing: CodeEditing;
    projectId: string;
    accounts: CodeAccount[];
    pools: CodePool[];
    providers: PaidTargetOption[];
    routes: CodeRoute[];
    allowed: boolean;
    onDraftChange: (dirty: boolean) => void;
    onBusyChange?: (busy: boolean) => void;
    onSaved: () => Promise<void>;
    onCancel: () => void;
  } = $props();

  const shared = $derived({ projectId, allowed, onDraftChange, onBusyChange, onSaved, onCancel });
</script>

{#if editing.kind === 'accounts'}
  <AccountEditor current={editing.current} {accounts} {...shared} />
{:else if editing.kind === 'pools'}
  <PoolEditor current={editing.current} {accounts} {...shared} />
{:else if editing.kind === 'routes'}
  <RouteEditor current={editing.current} paid={editing.paid} {pools} {accounts} {providers} {...shared} />
{:else}
  <BudgetEditor current={editing.current} {routes} {...shared} />
{/if}
