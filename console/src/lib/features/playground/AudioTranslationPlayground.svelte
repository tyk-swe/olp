<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import PublicKeyField from './PublicKeyField.svelte';
  import { translateAudio, translationFormats, type TranslationFormat } from './audioTranslation';
  import { usePublicClientAction } from './usePublicClientAction.svelte';

  let { route }: { route: string } = $props();
  let key = $state('');
  let files = $state<FileList>();
  let prompt = $state('');
  let temperature = $state('');
  let format = $state<TranslationFormat>('json');
  let result = $state<string | null>(null);
  const client = usePublicClientAction('Audio translation failed.', () => {
    key = '';
  });

  async function run(event: SubmitEvent) {
    event.preventDefault();
    const file = files?.[0];
    if (client.busy || !file) return;
    result = null;
    await client.run(
      (signal) => translateAudio(route, key, file, prompt, temperature, format, signal),
      (value) => {
        result = value;
      }
    );
  }

  function clear() {
    client.reset();
    result = null;
  }
</script>

<form class="card stack-card" onsubmit={run}>
  <h2>Translate audio into English</h2>
  <p class="section-help">
    The original file is uploaded to the selected route, and the request is billed when it runs. Empty optional controls
    use the provider's defaults.
  </p>
  <div class="form-grid">
    <PublicKeyField help="Held only in this tab and sent to the same-origin public API." bind:value={key} />
    <div class="form-field">
      <label for="translation-file">Audio file</label>
      <input id="translation-file" type="file" accept="audio/*,.mp4,.webm" bind:files />
    </div>
    <TextareaField label="English prompt (optional)" full bind:value={prompt} rows={3} />
    <InputField label="Temperature (optional)" type="text" inputmode="decimal" bind:value={temperature} />
    <SelectField
      label="Response format"
      bind:value={format}
      options={translationFormats.map((item) => ({ value: item, label: item }))}
    />
  </div>
  <FormActions
    submit="Run billable translation"
    busyLabel="Translating…"
    busy={client.busy}
    disabled={!key || !route || !files?.[0]}
  >
    {#if client.busy}<Button onclick={client.cancel}>Cancel delivery</Button>{/if}
    {#if result !== null}<Button variant="quiet" onclick={clear}>Clear result</Button>{/if}
  </FormActions>
  <FormErrorSummary message={client.error} />
  {#if result !== null}<pre class="code-block" aria-label="Native audio translation result">{result}</pre>{/if}
</form>
