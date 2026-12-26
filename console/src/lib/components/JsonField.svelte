<script lang="ts">
  import type { HTMLTextareaAttributes } from 'svelte/elements';
  import Button from './Button.svelte';
  import FormField from './FormField.svelte';
  import { restoreFocusAfterUnmount } from '#lib/a11y/focusHandoff.js';
  import { formatJsonText, validateJsonText, type JsonRootType } from '#lib/editing/json.js';

  type Props = Omit<
    HTMLTextareaAttributes,
    'id' | 'value' | 'aria-invalid' | 'aria-describedby' | 'bind:value' | 'oninput' | 'onblur'
  > & {
    label: string;
    value?: string;
    error?: string;
    hint?: string;
    full?: boolean;
    rootType?: JsonRootType;
    allowEmpty?: boolean;
    template?: string | (() => string);
    templateLabel?: string;
    onValueChange?: (value: string) => void;
    oninput?: HTMLTextareaAttributes['oninput'];
    onblur?: HTMLTextareaAttributes['onblur'];
  };

  let {
    label,
    value = $bindable(''),
    error,
    hint,
    full = false,
    rootType = 'object',
    allowEmpty,
    template,
    templateLabel = 'Insert example',
    rows = 6,
    disabled = false,
    readonly = false,
    required = false,
    class: className = '',
    onValueChange,
    oninput,
    onblur,
    ...input
  }: Props = $props();

  let touched = $state(false);
  let textareaEl = $state<HTMLTextAreaElement>();

  const effectiveAllowEmpty = $derived(allowEmpty ?? !required);
  const trimmed = $derived(value.trim());
  const isEmptyOrBlankContainer = $derived(!trimmed || trimmed === '{}' || trimmed === '[]');
  const canInsertTemplate = $derived(Boolean(template) && !disabled && !readonly && isEmptyOrBlankContainer);

  const liveError = $derived.by(() => {
    if (!touched && !trimmed) return undefined;
    const checked = validateJsonText(value, { rootType, allowEmpty: effectiveAllowEmpty });
    return checked.ok ? undefined : checked.error;
  });

  const displayedError = $derived(error || liveError);

  function format() {
    if (disabled || readonly) return;
    touched = true;
    const formatted = formatJsonText(value, rootType);
    if (!formatted.ok) return;
    value = formatted.formatted;
    onValueChange?.(value);
  }

  function insertExample(origin?: Element | null) {
    if (!template || disabled || readonly) return;
    value = typeof template === 'function' ? template() : template;
    touched = true;
    onValueChange?.(value);
    void restoreFocusAfterUnmount(() => textareaEl, { origin, preventScroll: true });
  }
</script>

<FormField {label} error={displayedError} {hint} {full} required={Boolean(required)}>
  {#snippet control(attributes)}
    <div class="json-field">
      <div class="json-toolbar">
        {#if canInsertTemplate}
          <Button small variant="quiet" onclick={(event) => insertExample(event.currentTarget)}>{templateLabel}</Button>
        {/if}
        <Button small variant="quiet" disabled={disabled || readonly || !trimmed} onclick={format}>Format</Button>
      </div>
      <textarea
        bind:this={textareaEl}
        {...attributes}
        {...input}
        class={['mono', className].filter(Boolean).join(' ')}
        {rows}
        {disabled}
        {readonly}
        {required}
        spellcheck="false"
        bind:value
        oninput={(event) => {
          if (event.currentTarget.value.trim()) touched = true;
          onValueChange?.(event.currentTarget.value);
          oninput?.(event);
        }}
        onblur={(event) => {
          touched = true;
          onblur?.(event);
        }}></textarea>
    </div>
  {/snippet}
</FormField>

<style>
  .json-field {
    display: grid;
    gap: 0.375rem;
  }

  .json-toolbar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: flex-end;
    gap: 0.375rem;
  }
</style>
