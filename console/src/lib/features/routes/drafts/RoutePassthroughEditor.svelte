<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import type { RouteDraftEditorState } from './routeDraftEditor.svelte.js';
  import {
    emptyPassthrough,
    parsePassthroughHeaders,
    parsePassthroughLines,
    validatePassthroughConfig,
    type PassthroughConfig
  } from './routePassthrough.js';
  import { PASSTHROUGH_METHODS } from '#lib/management/enums.js';
  let { editor }: { editor: RouteDraftEditorState } = $props();
  const config = $derived(editor.behavior.passthrough ?? null);
  const problem = $derived(validatePassthroughConfig(config));
  function update(next: PassthroughConfig | null) {
    editor.behavior = { ...editor.behavior, passthrough: next };
    editor.touch();
  }
  function toggle(enabled: boolean) {
    if (enabled) {
      update(emptyPassthrough());
      editor.operations = ['passthrough'];
      editor.maxAttempts = 1;
    } else {
      update(null);
      // The server refuses the passthrough operation without a binding.
      editor.operations = editor.operations.filter((operation) => operation !== 'passthrough');
    }
  }
  function patch(change: Partial<PassthroughConfig>) {
    if (config) update({ ...config, ...change });
  }
  function toggleMethod(method: string, checked: boolean) {
    if (!config) return;
    patch({
      methods: checked
        ? [...config.methods, method as PassthroughConfig['methods'][number]]
        : config.methods.filter((item) => item !== method)
    });
  }
</script>

<section class="card stack-card" aria-labelledby="route-passthrough-heading">
  <h2 id="route-passthrough-heading">Governed pass-through</h2>
  <CheckField
    label="Serve unmodeled provider endpoints through this route"
    checked={config !== null}
    disabled={!editor.canManage || Boolean(editor.busy)}
    onchange={(event) => toggle(event.currentTarget.checked)}
  />
  {#if config}
    <Callout tone="warning" title="Uncertified">
      This route advertises uncertified, binds exactly one connection, and cannot use fallback, mirroring, translation,
      response caching or guardrails.
    </Callout>
    <InputField
      label="Native dialect segment"
      hint={'Callers use /native/{dialect}/routes/{route}/… and keys must name this route.'}
      value={config.dialect}
      disabled={!editor.canManage}
      oninput={(event) => patch({ dialect: event.currentTarget.value })}
    />
    <fieldset class="methods">
      <legend>Methods</legend>
      {#each PASSTHROUGH_METHODS as method (method)}
        <CheckField
          label={method}
          checked={config.methods.includes(method)}
          disabled={!editor.canManage}
          onchange={(event) => toggleMethod(method, event.currentTarget.checked)}
        />
      {/each}
    </fieldset>
    <TextareaField
      label="Path patterns, one per line"
      hint="Anchored segment patterns. * matches one nonempty segment."
      rows={4}
      value={config.paths.join('\n')}
      disabled={!editor.canManage}
      onchange={(event) => patch({ paths: parsePassthroughLines(event.currentTarget.value) })}
    />
    <TextareaField
      label="Allowed query names, one per line"
      rows={3}
      value={(config.query ?? []).join('\n')}
      disabled={!editor.canManage}
      onchange={(event) => patch({ query: parsePassthroughLines(event.currentTarget.value) })}
    />
    <TextareaField
      label="Forwarded headers, one per line"
      hint="Hop-by-hop and caller auth headers are stripped."
      rows={3}
      value={(config.headers ?? []).join('\n')}
      disabled={!editor.canManage}
      onchange={(event) => patch({ headers: parsePassthroughHeaders(event.currentTarget.value) })}
    />
    <CheckField
      label="I acknowledge this endpoint may create opaque provider state and unmetered work"
      checked={config.acknowledge_opaque_unmetered}
      disabled={!editor.canManage}
      onchange={(event) => patch({ acknowledge_opaque_unmetered: event.currentTarget.checked })}
    />
    <FormErrorSummary message={problem ?? undefined} />
  {/if}
</section>

<style>
  .methods {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem 1.25rem;
  }
</style>
