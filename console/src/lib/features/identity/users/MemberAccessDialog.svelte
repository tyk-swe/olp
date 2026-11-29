<script lang="ts">
  import { untrack } from 'svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { FIXED_ROLES } from '#lib/session/authorization.js';
  import type { User } from '#lib/domain/users/api.js';
  import { ROLE_DETAILS, SCOPE_DETAILS } from './roles';

  let {
    user,
    onSave,
    onClose
  }: {
    user: User;
    onSave: (patch: Pick<User, 'role' | 'access_scope'>) => Promise<boolean>;
    onClose: () => void;
  } = $props();
  const accessScopes = Object.keys(SCOPE_DETAILS) as User['access_scope'][];

  let role = $state(untrack(() => user.role));
  let scope = $state(untrack(() => user.access_scope));
  const saveAction = useAction();
  const dirty = $derived(role !== user.role || scope !== user.access_scope);
</script>

<Dialog
  title="Change access for {user.display_name}"
  description="They’ll be signed out everywhere and pick up the new access when they sign in again. Their API keys keep working."
  {onClose}
>
  {#snippet children(close)}
    <form
      class="access-form"
      onsubmit={async (event) => {
        event.preventDefault();
        if (!dirty || saveAction.busy) return;
        await saveAction.run(
          () => onSave({ role, access_scope: scope }),
          (saved) => {
            if (saved) close();
          }
        );
      }}
    >
      <fieldset>
        <legend>Role</legend>
        {#each FIXED_ROLES as option (option)}
          <label class="option">
            <input type="radio" name="role" value={option} bind:group={role} />
            <span>
              <strong>{ROLE_DETAILS[option].label}</strong>
              <small>{ROLE_DETAILS[option].summary}</small>
            </span>
          </label>
        {/each}
      </fieldset>
      <fieldset>
        <legend>Where it applies</legend>
        {#each accessScopes as option (option)}
          <label class="option">
            <input
              type="radio"
              name="scope"
              value={option}
              bind:group={scope}
            />
            <span>
              <strong>{SCOPE_DETAILS[option].label}</strong>
              <small>{SCOPE_DETAILS[option].summary}</small>
            </span>
          </label>
        {/each}
      </fieldset>
      <div class="form-actions">
        <button class="button button-secondary" type="button" onclick={close}>
          Cancel
        </button>
        <button
          class="button button-primary"
          type="submit"
          disabled={!dirty || saveAction.busy}
          aria-busy={saveAction.busy}
        >
          {saveAction.busy ? 'Saving…' : 'Save and sign them out'}
        </button>
      </div>
    </form>
  {/snippet}
</Dialog>

<style>
  .access-form {
    display: grid;
    gap: 1.25rem;
  }

  fieldset {
    display: grid;
    gap: var(--space-tight);
    margin: 0;
    padding: 0;
    border: 0;
  }

  legend {
    margin-bottom: var(--space-tight);
    font-weight: 600;
  }

  .option {
    display: flex;
    align-items: start;
    gap: 0.75rem;
    padding: 0.625rem 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-item);
    cursor: pointer;
  }

  .option:has(input:checked) {
    border-color: var(--foreground);
    background: var(--surface-selected);
  }

  .option input {
    margin-top: 0.2rem;
  }

  .option span {
    display: grid;
    gap: 0.125rem;
  }

  .option small {
    color: var(--foreground-muted);
  }

  .form-actions {
    justify-content: flex-end;
  }
</style>
