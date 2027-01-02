<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { apiKeyOptions } from '#lib/domain/options.js';
  import type { listServers, MCPServer } from '#lib/features/agents/servers/serverApi.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { Fields, PageState } from './grantsState.js';

  let {
    pageState,
    servers,
    serverDetail,
    working,
    busy = false,
    setField,
    selectServer,
    saveConfiguration,
    startEnrollment
  }: {
    pageState: PageState;
    servers: CreateQueryResult<Awaited<ReturnType<typeof listServers>>>;
    serverDetail: CreateQueryResult<MCPServer>;
    working: boolean;
    busy?: boolean;
    setField: (field: keyof Fields, value: string) => void;
    selectServer: (requested: string) => Promise<boolean>;
    saveConfiguration: () => Promise<void>;
    startEnrollment: () => Promise<void>;
  } = $props();
</script>

<section class="section">
  <h2>Server authorization</h2>
  <QueryView query={servers} loading="Loading servers…" errorTitle="Servers didn’t load" compact keepOnRefreshError>
    <SelectField
      label="Registered server"
      placeholder="Select a server"
      options={(servers.data ?? []).map((item) => ({ value: item.id, label: item.name }))}
      value={pageState.selection.id}
      onchange={async (event) => {
        const control = event.currentTarget;
        const next = control.value;
        if (!(await selectServer(next))) {
          control.value = pageState.selection.id;
        }
      }}
    />
    {#if pageState.selection.id}
      <QueryView query={serverDetail} loading="Loading server…" errorTitle="Server didn’t load" keepOnRefreshError>
        {#if pageState.server}
          <form
            novalidate
            class="card form-card"
            onsubmit={(event) => {
              event.preventDefault();
              void saveConfiguration();
            }}
          >
            <FormRequiredLegend />
            <InputField
              label="Client ID"
              required
              value={pageState.fields.clientID}
              oninput={(event) => setField('clientID', event.currentTarget.value)}
            />
            <InputField
              label="Audience"
              required
              value={pageState.fields.audience}
              oninput={(event) => setField('audience', event.currentTarget.value)}
            />
            <InputField
              label="Scopes"
              required
              value={pageState.fields.scopes}
              oninput={(event) => setField('scopes', event.currentTarget.value)}
            />
            <InputField
              label="Authorization endpoint"
              type="url"
              disabled={Boolean(pageState.fields.entraIssuer.trim())}
              required={!pageState.fields.entraIssuer.trim()}
              value={pageState.fields.authorizationEndpoint}
              oninput={(event) => setField('authorizationEndpoint', event.currentTarget.value)}
            />
            <InputField
              label="Token endpoint"
              type="url"
              required
              value={pageState.fields.tokenEndpoint}
              oninput={(event) => setField('tokenEndpoint', event.currentTarget.value)}
            />
            <InputField
              label="Device authorization endpoint"
              type="url"
              disabled={Boolean(pageState.fields.entraIssuer.trim())}
              value={pageState.fields.deviceEndpoint}
              oninput={(event) => setField('deviceEndpoint', event.currentTarget.value)}
            />
            <fieldset>
              <legend>Entra on-behalf-of authorization</legend>
              <p class="section-help">Needs a registered workload issuer and middle-tier client ID.</p>
              <InputField
                label="Trusted Entra issuer"
                type="url"
                value={pageState.fields.entraIssuer}
                oninput={(event) => setField('entraIssuer', event.currentTarget.value)}
              />
              <InputField
                label="Middle-tier client secret"
                type="password"
                autocomplete="new-password"
                value={pageState.fields.entraClientSecret}
                oninput={(event) => setField('entraClientSecret', event.currentTarget.value)}
              />
              <p class="section-help">Blank keeps existing secret. Blank issuer uses browser auth.</p>
            </fieldset>
            <fieldset>
              <legend>Delegated identity</legend>
              <p class="section-help">Blank issuer disables signing.</p>
              <InputField
                label="Delegated issuer"
                type="url"
                value={pageState.fields.delegatedIssuer}
                oninput={(event) => setField('delegatedIssuer', event.currentTarget.value)}
              />
              <InputField
                label="Delegated audience"
                value={pageState.fields.delegatedAudience}
                oninput={(event) => setField('delegatedAudience', event.currentTarget.value)}
              />
              <TextareaField
                label="PKCS8 Ed25519 signing key"
                full
                autocomplete="off"
                spellcheck="false"
                value={pageState.fields.signingKey}
                oninput={(event) => setField('signingKey', event.currentTarget.value)}
              />
            </fieldset>
            <FormActions sticky submit="Save authorization settings" busy={working} />
          </form>
          {#if pageState.server.oauth?.entra_obo}<Callout>
              Entra grants are created by verified delegated user requests. Browser enrollment is unavailable for this
              server.
            </Callout>{/if}
          <form
            novalidate
            class="card form-card"
            onsubmit={(event) => {
              event.preventDefault();
              void startEnrollment();
            }}
          >
            <FormField label="API key" required>
              {#snippet control(attributes)}
                <EntityPicker
                  {...attributes}
                  source={apiKeyOptions}
                  emptyLabel="Choose an API key"
                  value={pageState.fields.keyID}
                  onchange={(next) => setField('keyID', next)}
                />
              {/snippet}
            </FormField>
            <div class="page-actions">
              <Button
                type="submit"
                disabled={working ||
                  !pageState.server.oauth ||
                  Boolean(pageState.server.oauth.entra_obo) ||
                  !pageState.fields.keyID.trim()}
                {busy}
              >
                Start key enrollment
              </Button>
            </div>
          </form>
        {/if}
      </QueryView>
    {/if}
  </QueryView>
</section>
