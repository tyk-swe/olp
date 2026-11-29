<script lang="ts">
  let {
    value = $bindable(''),
    disabled = false,
    error
  }: { value?: string; disabled?: boolean; error?: string } = $props();
  const id = $props.id();
  const errorId = `${id}-error`;
</script>

<div class="form-field">
  <label for={id}>Pinned external credential reference</label>
  <textarea
    {id}
    class="mono"
    aria-label="Pinned external credential reference"
    aria-invalid={error ? 'true' : undefined}
    aria-describedby={error ? errorId : undefined}
    bind:value
    {disabled}
    rows="5"
    spellcheck="false"
    placeholder={'{"store":"gcp","secret_id":"projects/project/secrets/provider","version":"1"}'}
  ></textarea>
  {#if error}<p class="field-error" id={errorId}>{error}</p>{/if}
  <small>
    Use AWS Secrets Manager, GCP Secret Manager, Azure Key Vault or Vault KV v2
    with an immutable version. The server reads it with its workload identity
    and validates it before activation.
  </small>
</div>
