<script lang="ts">
  import type { Snippet } from 'svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import KeyValueField from '#lib/components/KeyValueField.svelte';
  import { nativeResourceByteLimit, type NativeEndpoint } from './nativeLifecycle';

  const uploadLimitMiB = Math.floor(nativeResourceByteLimit / (1024 * 1024));

  let {
    endpoint,
    supportsMultipart,
    requiresMultipart,
    multipart,
    filePickerKey,
    showJson = true,
    hint,
    template = '{\n  "display_title": ""\n}',
    jsonPlaceholder = '{}',
    upload = $bindable(),
    body = $bindable(),
    files = $bindable(),
    children
  }: {
    endpoint: NativeEndpoint;
    supportsMultipart: boolean;
    requiresMultipart: boolean;
    multipart: boolean;
    filePickerKey: number;
    showJson?: boolean;
    hint?: string;
    template?: string;
    jsonPlaceholder?: string;
    upload: boolean;
    body: string;
    files: File[];
    children?: Snippet;
  } = $props();
</script>

{#if supportsMultipart && !requiresMultipart}
  <CheckField
    label="Upload a file instead of referencing an existing file"
    bind:checked={upload}
    onchange={(event) => {
      if (endpoint.kind === 'container_file' && event.currentTarget.checked) {
        body = '{}';
      }
    }}
  />
{/if}
{#if multipart}
  {#if endpoint.kind !== 'container_file'}
    <KeyValueField
      label="Multipart text fields"
      jsonLabel="Multipart text fields (JSON)"
      {showJson}
      {hint}
      keyPlaceholder="display_title"
      valuePlaceholder="Enter value"
      {template}
      {jsonPlaceholder}
      bind:value={body}
    />
  {/if}
  {#key filePickerKey}
    <FormField
      label={requiresMultipart ? 'Skill files' : 'Container file'}
      hint={`${uploadLimitMiB} MiB total.`}
      required
    >
      {#snippet control(attributes)}
        <input
          {...attributes}
          type="file"
          multiple={requiresMultipart}
          onchange={(event) => {
            files = Array.from(event.currentTarget.files ?? []);
          }}
        />
      {/snippet}
    </FormField>
  {/key}
{:else}
  {@render children?.()}
{/if}
