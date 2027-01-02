import { normalizeDecimal } from '#lib/editing/validation.js';
import type { Draft, Publication, PublicationCommand, PublicationLabel, ToolPin } from './publicationApi.js';
import type { MCPServer } from '#lib/features/agents/servers/serverApi.js';
import type { PublicationKind } from '#lib/domain/publications/api.js';
import type { ServerPricingForm } from '#lib/features/agents/servers/serverPricing.js';
import type { components } from '#lib/management/schema.js';

export type PublicationForm = {
  project: string;
  name: string;
  collectionId: string;
  tools: ToolPin[];
  variables: string;
  optionalVariables: string;
  messages: components['schemas']['PromptMessage'][];
  temperature: string;
  topP: string;
  maxOutputTokens: string;
  protocol: components['schemas']['AgentDefinition']['protocol'];
  endpoint: string;
  cardDigest: string;
  oauthEnabled: boolean;
  oauthEntra: boolean;
  oauthEntraIssuer: string;
  oauthClientID: string;
  oauthAudience: string;
  oauthScopes: string;
  oauthAuthorizationEndpoint: string;
  oauthTokenEndpoint: string;
  oauthDeviceEndpoint: string;
  pricingRevision: string;
  maxCost: string;
  messagePrice: string;
  remoteWorkBoundSeconds: string;
  maxTaskContinuations: string;
  taskDeadlineSeconds: string;
  toolsetRevisions: string;
  routeRevisions: string;
};
const resourceIDs = (raw: string) => raw.split(/[\s,]+/).filter(Boolean);
export function publicationForm(current: Publication | null = null): PublicationForm {
  const d = current?.draft;
  const schema = d?.prompt?.variable_schema;
  return {
    project: d?.project_id ?? '',
    name: d?.name ?? '',
    collectionId: current?.collection_id ?? '',
    tools: (d?.toolset?.tools ?? []).map((tool) => ({ ...tool })),
    variables: (schema?.required ?? []).join(', '),
    optionalVariables: Object.keys(schema?.properties ?? {})
      .filter((name) => !schema?.required?.includes(name))
      .join(', '),
    messages: d?.prompt?.messages?.length
      ? d.prompt.messages.map((message) => ({ ...message }))
      : [{ role: 'user', content: '' }],
    temperature: d?.prompt?.default_parameters?.temperature?.toString() ?? '',
    topP: d?.prompt?.default_parameters?.top_p?.toString() ?? '',
    maxOutputTokens: d?.prompt?.default_parameters?.max_output_tokens?.toString() ?? '',
    protocol: d?.agent?.protocol ?? 'a2a-1.0.0',
    endpoint: d?.agent?.endpoint ?? '',
    cardDigest: d?.agent?.card_digest ?? '',
    oauthEnabled: !!d?.agent?.oauth,
    oauthEntra: !!d?.agent?.oauth?.entra_obo,
    oauthEntraIssuer: d?.agent?.oauth?.entra_obo?.issuer ?? '',
    oauthClientID: d?.agent?.oauth?.client_id ?? '',
    oauthAudience: d?.agent?.oauth?.audience ?? '',
    oauthScopes: d?.agent?.oauth?.scopes.join(' ') ?? '',
    oauthAuthorizationEndpoint: d?.agent?.oauth?.authorization_endpoint ?? '',
    oauthTokenEndpoint: d?.agent?.oauth?.token_endpoint ?? '',
    oauthDeviceEndpoint: d?.agent?.oauth?.device_authorization_endpoint ?? '',
    pricingRevision: d?.agent?.pricing_revision_id ?? '',
    maxCost: d?.agent?.max_cost ?? '',
    messagePrice: d?.agent?.message_price ?? '',
    remoteWorkBoundSeconds:
      d?.agent?.remote_work_bound_seconds === undefined ? '' : String(d.agent.remote_work_bound_seconds),
    maxTaskContinuations: d?.agent?.max_task_continuations === undefined ? '' : String(d.agent.max_task_continuations),
    taskDeadlineSeconds: d?.agent?.task_deadline_seconds === undefined ? '' : String(d.agent.task_deadline_seconds),
    toolsetRevisions: d?.agent?.toolset_revisions.join('\n') ?? '',
    routeRevisions: d?.agent?.route_revisions.join('\n') ?? ''
  };
}
export function publicationInput(kind: PublicationKind, form: PublicationForm): Draft {
  const base = { project_id: form.project, name: form.name.trim() };
  if (kind === 'toolsets') return { ...base, toolset: { tools: form.tools.map((tool) => ({ ...tool })) } };
  if (kind === 'prompts') {
    const required = resourceIDs(form.variables);
    const names = [...required, ...resourceIDs(form.optionalVariables)];
    const defaults = {
      ...(form.temperature.trim() !== '' ? { temperature: Number(normalizeDecimal(form.temperature)) } : {}),
      ...(form.topP.trim() !== '' ? { top_p: Number(normalizeDecimal(form.topP)) } : {}),
      ...(form.maxOutputTokens.trim() !== '' ? { max_output_tokens: Number(form.maxOutputTokens.trim()) } : {})
    };
    const prompt: NonNullable<Draft['prompt']> = {
      messages: form.messages.map((message) => ({ ...message })),
      variable_schema: {
        type: 'object',
        properties: Object.fromEntries(names.map((name) => [name, { type: 'string' as const }])),
        required,
        additionalProperties: false
      },
      ...(Object.keys(defaults).length ? { default_parameters: defaults } : {})
    };
    return { ...base, prompt, ...(form.collectionId ? { collection_id: form.collectionId } : { collection_id: null }) };
  }
  return {
    ...base,
    agent: {
      protocol: form.protocol,
      endpoint: form.endpoint.trim(),
      card_digest: form.cardDigest.trim().toLowerCase(),
      ...(form.oauthEnabled
        ? {
            oauth: {
              client_id: form.oauthClientID.trim(),
              audience: form.oauthAudience.trim(),
              scopes: form.oauthScopes.split(/\s+/).filter(Boolean),
              ...(form.oauthEntra
                ? { entra_obo: { issuer: form.oauthEntraIssuer.trim() } }
                : { authorization_endpoint: form.oauthAuthorizationEndpoint.trim() }),
              token_endpoint: form.oauthTokenEndpoint.trim(),
              ...(!form.oauthEntra && form.oauthDeviceEndpoint.trim()
                ? { device_authorization_endpoint: form.oauthDeviceEndpoint.trim() }
                : {})
            }
          }
        : {}),
      pricing_revision_id: form.pricingRevision.trim(),
      max_cost: normalizeDecimal(form.maxCost),
      ...(form.messagePrice.trim() !== '' ? { message_price: normalizeDecimal(form.messagePrice) } : {}),
      ...(form.remoteWorkBoundSeconds.trim() !== ''
        ? { remote_work_bound_seconds: Number(form.remoteWorkBoundSeconds.trim()) }
        : {}),
      ...(form.maxTaskContinuations.trim() !== ''
        ? { max_task_continuations: Number(form.maxTaskContinuations.trim()) }
        : {}),
      ...(form.taskDeadlineSeconds.trim() !== ''
        ? { task_deadline_seconds: Number(form.taskDeadlineSeconds.trim()) }
        : {}),
      toolset_revisions: resourceIDs(form.toolsetRevisions),
      route_revisions: resourceIDs(form.routeRevisions)
    }
  };
}
export type PublicationEditorDraft = {
  form: PublicationForm;
  server: MCPServer | null;
  serverID: string;
  pricing: ServerPricingForm | null;
  credential: string;
  removeCredential: boolean;
  entraClientSecret: string;
  revisionID: string;
};

export function publicationDraft(current: Publication | null = null): PublicationEditorDraft {
  return {
    form: publicationForm(current),
    server: null,
    serverID: '',
    pricing: null,
    credential: '',
    removeCredential: false,
    entraClientSecret: '',
    revisionID: current?.revision_id ?? ''
  };
}

export type PublicationAction = 'save' | 'publish' | 'retire' | PublicationLabel;
export type PublicationCommandResult = { ok: true; command: PublicationCommand } | { ok: false; message: string };

type PublicationEdits = {
  kind: PublicationKind;
  current: Publication | null;
  action: PublicationAction;
  form: PublicationForm;
  credential: string;
  entraClientSecret: string;
  removeCredential: boolean;
  revision: string;
};

export function publicationCommand(edits: PublicationEdits): PublicationCommandResult {
  const { kind, current, action, form } = edits;
  if (action === 'save') {
    const draft = publicationInput(kind, form);
    const input: Draft =
      kind !== 'agents'
        ? draft
        : {
            ...draft,
            ...(form.oauthEnabled || edits.removeCredential
              ? { credential: null }
              : edits.credential
                ? { credential: edits.credential }
                : {}),
            ...(form.oauthEnabled && form.oauthEntra && edits.entraClientSecret
              ? { entra_client_secret: edits.entraClientSecret }
              : {})
          };
    return {
      ok: true,
      command: current
        ? { action: 'update', kind, observed: { id: current.id, etag: current.etag }, input }
        : { action: 'create', kind, input }
    };
  }
  if (!current) return { ok: false, message: 'Save the draft first.' };
  const observed = { id: current.id, etag: current.etag };
  if (action === 'publish' || action === 'retire') return { ok: true, command: { action, kind, observed } };
  if (kind !== 'prompts') return { ok: false, message: 'Only prompts have publication labels.' };
  if (!edits.revision) return { ok: false, message: 'Choose a revision first.' };
  return { ok: true, command: { action: 'label', observed, label: action, revision: edits.revision } };
}

export type ToolPinResult = { ok: true; pin: ToolPin } | { ok: false; message: string };
export async function toolPin(server: MCPServer, name: string): Promise<ToolPinResult> {
  if (!server.enabled || server.retired_at || !server.catalog.tools.some((tool) => tool.name === name))
    return { ok: false, message: 'Choose a tool from an enabled certified server.' };
  const digest = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(name));
  const suffix = [...new Uint8Array(digest).slice(0, 16)].map((byte) => byte.toString(16).padStart(2, '0')).join('');
  return {
    ok: true,
    pin: {
      server_id: server.id,
      revision_id: server.revision_id,
      catalog_digest: server.catalog.digest,
      name,
      alias: `t_${server.id.replaceAll('-', '')}_${suffix}`
    }
  };
}
