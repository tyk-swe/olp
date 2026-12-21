<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Button from '#lib/components/Button.svelte';
  import { onDestroy } from 'svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { enrollMFA, mfaKindLabels, verifyMFA, type MFAKind } from './api';
  import type { components } from '#lib/management/schema.js';
  import type { MFAEnrollment, MFAVerification } from '#lib/session/mfaChallenge.js';
  import type { MFARequest } from '#lib/session/mfaPrompt.svelte.js';

  async function webauthnCredential(
    publicKey: unknown,
    mode: 'create' | 'get',
    signal: AbortSignal
  ): Promise<Record<string, unknown>> {
    if (typeof PublicKeyCredential === 'undefined' || !window.isSecureContext)
      throw new Error('Security keys require a supported browser and a secure origin.');
    const result =
      mode === 'create'
        ? await navigator.credentials.create({
            publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(
              publicKey as PublicKeyCredentialCreationOptionsJSON
            ),
            signal
          })
        : await navigator.credentials.get({
            publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(
              publicKey as PublicKeyCredentialRequestOptionsJSON
            ),
            signal
          });
    if (!(result instanceof PublicKeyCredential)) throw new Error('No security-key response was received.');
    return { ...result.toJSON() };
  }
  let { request, onComplete }: { request: MFARequest; onComplete: (result?: MFAVerification) => void } = $props();
  const challenge = $derived(request.kind === 'challenge' ? request.challenge : undefined);
  const enrollment = $derived(request.kind === 'enrollment' ? request.enrollment : undefined);
  let started = $state<MFAEnrollment | null>(null);
  const current = $derived(started ?? enrollment);
  let method = $state<components['schemas']['MFAVerificationRequest']['method']>('totp');
  let code = $state('');
  let name = $state('My authenticator');
  let kind = $state<MFAKind>('totp');
  const mfa = useAction();
  let codes = $state<string[] | null>(null);
  let completed = $state<MFAVerification>();
  const methods = $derived(current ? [current.kind] : (challenge?.methods ?? []));
  const selected = $derived(methods.includes(method) ? method : methods[0]);
  const controller = new AbortController();
  onDestroy(() => controller.abort());
  async function begin() {
    await mfa.run(
      () => enrollMFA(kind, name, challenge?.challenge),
      (enrollment) => {
        started = enrollment;
      },
      { fallback: 'Enrollment could not be started.' }
    );
  }
  async function verify(event?: SubmitEvent) {
    event?.preventDefault();
    const token = current?.challenge ?? challenge?.challenge;
    if (!token || !selected) {
      mfa.check(formProblem('Start verification again.'));
      return;
    }
    await mfa.run(
      async () => {
        const credential =
          selected === 'webauthn'
            ? await webauthnCredential(
                (current?.public_key ?? challenge?.public_key)?.publicKey,
                current ? 'create' : 'get',
                controller.signal
              )
            : undefined;
        return await verifyMFA(
          { challenge: token, method: selected, ...(credential ? { credential } : { code }) },
          controller.signal
        );
      },
      (result) => {
        code = '';
        if (result && 'recovery_codes' in result && result.recovery_codes?.length) {
          codes = result.recovery_codes;
          completed = result;
        } else onComplete(result);
      },
      { fallback: 'Verification did not succeed.' }
    );
  }
</script>

<div class="flow">
  <FormErrorSummary message={mfa.error} />
  {#if codes}
    <h3>Save your recovery codes</h3>
    <p>Each code works once. Store them somewhere private before continuing. They are shown only now.</p>
    <TextareaField label="Recovery codes" rows={10} readonly value={codes.join('\n')} />
    <Button variant="primary" onclick={() => onComplete(completed)}>I saved my recovery codes</Button>
  {:else if challenge?.enrollment_required && !current}
    <p>
      This installation requires a second factor before local sign-in completes. Enroll an authenticator app or a
      security key.
    </p>
    <form
      onsubmit={(e) => {
        e.preventDefault();
        void begin();
      }}
    >
      <SelectField
        label="Authenticator"
        bind:value={kind}
        disabled={mfa.busy}
        options={Object.entries(mfaKindLabels).map(([value, label]) => ({
          value,
          label,
          disabled: value === 'webauthn' && challenge.webauthn_available === false
        }))}
      />
      <InputField label="Authenticator name" maxlength={100} required bind:value={name} disabled={mfa.busy} />
      <Button variant="primary" busy={mfa.busy} type="submit">
        {mfa.busy ? 'Starting…' : 'Start enrollment'}
      </Button>
    </form>
  {:else}
    {#if current?.kind === 'totp'}<p>
        Scan this code with your authenticator app, then enter its current six-digit code.
      </p>
      <img class="qr" src={current.qr_code} alt="Authenticator enrollment QR code" width="256" height="256" />
      <InputField label="Manual setup key" readonly value={current.secret} />{/if}
    <form onsubmit={verify}>
      {#if methods.length > 1}
        <SelectField
          label="Verification method"
          bind:value={method}
          disabled={mfa.busy}
          options={methods.map((value) => ({
            value,
            label:
              value === 'totp'
                ? 'Authenticator app'
                : value === 'recovery'
                  ? 'Recovery code'
                  : 'Security key or passkey'
          }))}
        />
      {/if}
      {#if selected !== 'webauthn'}<InputField
          label={selected === 'recovery' ? 'Recovery code' : 'Authentication code'}
          data-autofocus
          bind:value={code}
          required
          maxlength={128}
          inputmode={selected === 'totp' ? 'numeric' : 'text'}
          autocomplete="one-time-code"
          disabled={mfa.busy}
        />{:else}<p>Use your security key or passkey and confirm its PIN or device verification.</p>{/if}
      <Button variant="primary" busy={mfa.busy} type="submit">
        {mfa.busy ? 'Verifying…' : selected === 'webauthn' ? 'Use security key' : 'Verify'}
      </Button>
    </form>
  {/if}
</div>

<style>
  .flow,
  form {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--space);
  }

  h3 {
    margin: 0;
    font-size: var(--text-body);
    font-weight: 600;
  }

  p {
    margin: 0;
  }

  .flow :global(textarea) {
    font-family: var(--font-mono);
  }

  .qr {
    max-width: 100%;
    height: auto;
    justify-self: center;
    border-radius: var(--radius-item);
  }
</style>
