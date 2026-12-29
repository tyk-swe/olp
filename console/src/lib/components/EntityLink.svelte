<script lang="ts">
  import type { ClassValue } from 'svelte/elements';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import { resolveEntityLink, type EntityKind } from '#lib/navigation/entityLinks.js';
  import { useRole } from '#lib/session/useRole.svelte.js';

  let {
    kind,
    id,
    label,
    mono = false,
    strong = false,
    truncate = false,
    copy = false,
    copyValue,
    copyLabel = 'Copy ID',
    copyAriaLabel,
    iconOnlyCopy = true,
    class: className
  }: {
    kind: EntityKind | string | null | undefined;
    id: string | null | undefined;
    label?: string | null;
    mono?: boolean;
    strong?: boolean;
    truncate?: boolean;
    copy?: boolean;
    copyValue?: string | null;
    copyLabel?: string;
    copyAriaLabel?: string;
    iconOnlyCopy?: boolean;
    class?: ClassValue;
  } = $props();

  const role = useRole();
  const resolved = $derived(resolveEntityLink(kind, id, role));
  const text = $derived(label ?? id ?? '—');
  const valueToCopy = $derived((copyValue ?? id)?.trim() || '');
</script>

<span class={['entity-ref', truncate && 'truncate', className]}>
  {#if resolved}
    <a
      class={['entity-link', 'entity-label', mono && 'mono', strong && 'strong']}
      href={resolved.href}
      title={truncate ? text : undefined}
    >
      {text}
    </a>
  {:else if strong}
    <strong class={['entity-label', mono && 'mono']} title={truncate ? text : undefined}>{text}</strong>
  {:else}
    <span class={['entity-label', mono && 'mono']} title={truncate ? text : undefined}>{text}</span>
  {/if}
  {#if copy && valueToCopy}
    {#if iconOnlyCopy}
      <CopyButton
        value={valueToCopy}
        label={copyLabel}
        ariaLabel={copyAriaLabel ?? `Copy ${valueToCopy}`}
        iconOnly
        class="entity-copy-btn"
      />
    {:else}
      <CopyButton
        value={valueToCopy}
        label={copyLabel}
        context={valueToCopy}
        class="button button-secondary button-sm"
      />
    {/if}
  {/if}
</span>

<style>
  .entity-ref {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.35rem;
    min-width: 0;
  }

  .entity-ref.truncate {
    flex-wrap: nowrap;
    max-width: 100%;
  }

  .entity-ref.truncate .entity-label {
    display: block;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    overflow-wrap: normal;
  }

  .entity-link {
    display: inline-flex;
    align-items: center;
    min-width: var(--target-min);
    min-height: var(--target-min);
    color: inherit;
    text-decoration: underline;
    text-decoration-color: var(--border-strong);
    text-underline-offset: 3px;
    overflow-wrap: anywhere;
  }

  .entity-link.strong {
    font-weight: 600;
  }

  @media (hover: hover) {
    .entity-link:hover {
      color: var(--foreground);
      text-decoration-color: currentColor;
    }
  }

  .entity-ref :global(.entity-copy-btn) {
    display: inline-flex;
    flex: none;
    align-items: center;
    justify-content: center;
    width: 1.5rem;
    height: 1.5rem;
    padding: 0;
    border: 0;
    border-radius: var(--radius-item);
    background: transparent;
    color: var(--foreground-muted);
    cursor: pointer;
  }

  @media (hover: hover) {
    .entity-ref :global(.entity-copy-btn:hover) {
      background: var(--surface-hover);
      color: var(--foreground);
    }
  }

  .entity-ref :global(.entity-copy-btn:focus-visible) {
    outline: 2px solid var(--focus);
    outline-offset: 1px;
  }
</style>
