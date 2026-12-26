<script module lang="ts">
  import { getContext } from 'svelte';

  export type FormDialogGuardEntry = { readonly dirty: () => boolean; readonly busy: () => boolean };

  type FormDialogGuardContext = { register(entry: FormDialogGuardEntry): () => void };

  const FORM_DIALOG_GUARD_KEY = Symbol('form-dialog-guard');

  /**
   * Registers a nested form's dirty and busy state with the enclosing FormDialog.
   * No-ops when the form is rendered outside a FormDialog (e.g. inline or standalone tests).
   */
  export function registerFormDialogGuard(state: { dirty?: () => boolean; busy?: () => boolean }): void {
    const context = getContext<FormDialogGuardContext | undefined>(FORM_DIALOG_GUARD_KEY);
    if (!context) return;
    $effect(() => context.register({ dirty: state.dirty ?? (() => false), busy: state.busy ?? (() => false) }));
  }
</script>

<script lang="ts">
  import { setContext, untrack, type Snippet } from 'svelte';
  import { SvelteSet } from 'svelte/reactivity';
  import Dialog from '#lib/components/Dialog.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';

  let {
    title,
    description,
    badge,
    placement = 'center',
    size = 'normal',
    dismissOnBackdrop = false,
    requiredLegend = false,
    busy,
    dirty,
    children: content,
    canClose = () => true,
    onClose = () => {}
  }: {
    title: string;
    badge?: Snippet;
    description?: string;
    placement?: 'center' | 'side';
    size?: 'normal' | 'wide';
    dismissOnBackdrop?: boolean;
    requiredLegend?: boolean;
    busy: boolean;
    dirty: boolean;
    children: Snippet<[close: () => void]>;
    canClose?: () => boolean;
    onClose?: () => void;
  } = $props();

  const guards = new SvelteSet<FormDialogGuardEntry>();

  setContext<FormDialogGuardContext>(FORM_DIALOG_GUARD_KEY, {
    register(entry) {
      untrack(() => guards.add(entry));
      return () => {
        untrack(() => guards.delete(entry));
      };
    }
  });

  const effectiveBusy = $derived(busy || [...guards].some((guard) => guard.busy()));
  const effectiveDirty = $derived(dirty || [...guards].some((guard) => guard.dirty()));
</script>

<Dialog
  {title}
  {description}
  {badge}
  {placement}
  {size}
  {dismissOnBackdrop}
  busy={effectiveBusy}
  dirty={effectiveDirty}
  canClose={() => !effectiveBusy && canClose()}
  {onClose}
>
  {#snippet children(close)}
    {#if requiredLegend}
      <FormRequiredLegend class="form-dialog-legend" />
    {/if}
    {@render content(close)}
  {/snippet}
</Dialog>
