import { isSha256Hex, validated, type Validation } from '#lib/editing/validation.js';
import type { components } from '#lib/management/schema.js';
import type { MCPOpenAPIOperation, MCPServer, MCPServerCatalogEntry, MCPServerUpdate } from './serverApi.js';
import {
  serverPricingForm,
  validateServerPricing,
  type ServerPricingField,
  type ServerPricingForm
} from './serverPricing.js';

type CreateRequest = components['schemas']['CreateMCPServerRequest'];
type OpenAPIInput = components['schemas']['MCPOpenAPIInput'];

export const transportLabels: Record<MCPServer['transport'], string> = {
  streamable_http: 'Streamable HTTP',
  stdio: 'Local stdio',
  openapi: 'OpenAPI spec'
};

export function operationKey(operation: Pick<MCPOpenAPIOperation, 'method' | 'path'>) {
  return `${operation.method} ${operation.path}`;
}

export type ServerDraft = {
  name: string;
  project: string;
  transport: CreateRequest['transport'];
  endpoint: string;
  enabled: boolean;
  credential: string;
  removeCredential: boolean;
  executable: string;
  digest: string;
  specSource: 'url' | 'file';
  specURL: string;
  specContent: string;
  specFileName: string;
  baseURL: string;
  discoveredTools: MCPOpenAPIOperation[];
  selectedTools: string[];
  oauth: boolean;
  clientID: string;
  audience: string;
  scopes: string;
  authorizationEndpoint: string;
  tokenEndpoint: string;
  deviceEndpoint: string;
  entraIssuer: string;
  entraSecret: string;
  delegation: boolean;
  delegationIssuer: string;
  delegationAudience: string;
  privateKey: string;
  pricing: ServerPricingForm;
};

export type ServerField =
  | Exclude<
      keyof ServerDraft,
      | 'enabled'
      | 'removeCredential'
      | 'oauth'
      | 'delegation'
      | 'pricing'
      | 'specSource'
      | 'specFileName'
      | 'discoveredTools'
    >
  | ServerPricingField;

export const serverFields: Readonly<Record<string, ServerField>> = {
  name: 'name',
  project_id: 'project',
  transport: 'transport',
  stdio: 'executable',
  endpoint: 'endpoint',
  openapi: 'specURL',
  'openapi.spec': 'specContent',
  'openapi.spec_url': 'specURL',
  'openapi.base_url': 'baseURL',
  'openapi.allow_operations': 'selectedTools',
  credential: 'credential',
  'oauth.entra_obo.issuer': 'entraIssuer',
  entra_client_secret: 'entraSecret',
  delegation_private_key: 'privateKey',
  unit_price: 'unitPrice',
  calls_per_minute: 'callsPerMinute',
  max_concurrency: 'maxConcurrency',
  per_key_calls_per_minute: 'perKeyCallsPerMinute',
  per_key_max_concurrency: 'perKeyMaxConcurrency'
};

const clearedSecrets: Pick<ServerDraft, 'credential' | 'entraSecret' | 'privateKey'> = {
  credential: '',
  entraSecret: '',
  privateKey: ''
};

export function serverDraft(server: MCPServer | null): ServerDraft {
  const oauth = server?.oauth;
  const operations = server?.openapi?.operations ?? [];
  return {
    name: server?.name ?? '',
    project: server?.project_id ?? '',
    transport: server?.transport ?? 'streamable_http',
    endpoint: server?.endpoint ?? '',
    enabled: server?.enabled ?? true,
    removeCredential: false,
    executable: server?.stdio?.executable ?? '',
    digest: server?.stdio?.digest ?? '',
    specSource: server?.openapi && !server.openapi.spec_url ? 'file' : 'url',
    specURL: server?.openapi?.spec_url ?? '',
    specContent: '',
    specFileName: '',
    baseURL: server?.openapi?.base_url ?? '',
    discoveredTools: operations,
    selectedTools: operations.map(operationKey),
    oauth: Boolean(oauth),
    clientID: oauth?.client_id ?? '',
    audience: oauth?.audience ?? '',
    scopes: oauth?.scopes.join(' ') ?? '',
    authorizationEndpoint: oauth?.authorization_endpoint ?? '',
    tokenEndpoint: oauth?.token_endpoint ?? '',
    deviceEndpoint: oauth?.device_authorization_endpoint ?? '',
    entraIssuer: oauth?.entra_obo?.issuer ?? '',
    delegation: Boolean(server?.delegation),
    delegationIssuer: server?.delegation?.issuer ?? '',
    delegationAudience: server?.delegation?.audience ?? '',
    ...clearedSecrets,
    pricing: server
      ? serverPricingForm(server)
      : {
          unitPrice: '',
          toolPrices: {},
          callsPerMinute: '60',
          maxConcurrency: '8',
          perKeyCallsPerMinute: '60',
          perKeyMaxConcurrency: '8'
        }
  };
}

export function serverDraftFromCatalog(entry: MCPServerCatalogEntry): ServerDraft {
  const base = serverDraft(null);
  const oauth = entry.auth_mode === 'oauth' ? entry.oauth : undefined;
  return {
    ...base,
    name: entry.display_name,
    transport: entry.transport,
    endpoint: entry.endpoint,
    oauth: Boolean(oauth),
    audience: oauth?.audience ?? '',
    scopes: oauth?.default_scopes.join(' ') ?? '',
    authorizationEndpoint: oauth?.authorization_endpoint ?? '',
    tokenEndpoint: oauth?.token_endpoint ?? '',
    deviceEndpoint: oauth?.device_authorization_endpoint ?? ''
  };
}

function blankError(value: string, message: string) {
  return value.trim() ? undefined : message;
}

function urlError(value: string) {
  return URL.canParse(value.trim()) ? undefined : 'Enter a full URL.';
}

function optionalUrlError(value: string) {
  return value.trim() ? urlError(value) : undefined;
}

function executableErrors({ executable, digest }: ServerDraft) {
  return {
    executable: blankError(executable, 'Enter the approved executable.'),
    digest: isSha256Hex(digest.trim().toLowerCase()) ? undefined : 'Enter 64 hexadecimal characters.'
  };
}

function openAPIErrors(draft: ServerDraft, creating: boolean) {
  const sourceErrors =
    draft.specSource === 'url'
      ? { specURL: creating ? urlError(draft.specURL) : optionalUrlError(draft.specURL) }
      : { specContent: creating ? blankError(draft.specContent, 'Upload an OpenAPI specification file.') : undefined };
  return {
    ...sourceErrors,
    baseURL: optionalUrlError(draft.baseURL),
    selectedTools:
      draft.discoveredTools.length > 0 && draft.selectedTools.length === 0
        ? 'Select at least one operation.'
        : undefined
  };
}

function oauthErrors(draft: ServerDraft) {
  if (!draft.oauth) return {};
  return {
    clientID: blankError(draft.clientID, 'Enter the client ID.'),
    audience: blankError(draft.audience, 'Enter the audience.'),
    scopes: blankError(draft.scopes, 'Enter at least one scope.'),
    authorizationEndpoint: optionalUrlError(draft.authorizationEndpoint),
    tokenEndpoint: urlError(draft.tokenEndpoint),
    deviceEndpoint: optionalUrlError(draft.deviceEndpoint)
  };
}

function delegationErrors(draft: ServerDraft) {
  if (!draft.delegation) return {};
  return {
    delegationIssuer: urlError(draft.delegationIssuer),
    delegationAudience: blankError(draft.delegationAudience, 'Enter the audience.')
  };
}

function connectionErrors(draft: ServerDraft, creating: boolean) {
  if (draft.transport === 'stdio') return creating ? executableErrors(draft) : {};
  if (draft.transport === 'openapi') {
    return { ...openAPIErrors(draft, creating), ...oauthErrors(draft), ...delegationErrors(draft) };
  }
  return { endpoint: urlError(draft.endpoint), ...oauthErrors(draft), ...delegationErrors(draft) };
}

function oauthInput(draft: ServerDraft) {
  const authorizationEndpoint = draft.authorizationEndpoint.trim();
  const deviceEndpoint = draft.deviceEndpoint.trim();
  const entraIssuer = draft.entraIssuer.trim();
  return {
    client_id: draft.clientID.trim(),
    audience: draft.audience.trim(),
    scopes: draft.scopes.split(/\s+/).filter(Boolean),
    token_endpoint: draft.tokenEndpoint.trim(),
    authorization_endpoint: authorizationEndpoint || undefined,
    device_authorization_endpoint: deviceEndpoint || undefined,
    entra_obo: entraIssuer ? { issuer: entraIssuer } : undefined
  };
}

function openAPIInput(draft: ServerDraft, current: MCPServer | null): OpenAPIInput | undefined {
  const specURL = draft.specSource === 'url' ? draft.specURL.trim() : '';
  const spec = draft.specSource === 'file' ? draft.specContent.trim() : '';
  const baseURL = draft.baseURL.trim();
  const saved = current?.openapi;
  if (
    saved &&
    !spec &&
    (saved.spec_url ?? '') === specURL &&
    (saved.base_url ?? '') === baseURL &&
    saved.operations.length === draft.selectedTools.length &&
    saved.operations.every((operation) => draft.selectedTools.includes(operationKey(operation)))
  )
    return undefined;
  const filterApplied = draft.discoveredTools.length > 0;
  return {
    ...(specURL ? { spec_url: specURL } : {}),
    ...(spec ? { spec } : {}),
    ...(baseURL ? { base_url: baseURL } : {}),
    ...(filterApplied ? { allow_operations: [...draft.selectedTools] } : {})
  };
}

function connectionInput(draft: ServerDraft, current: MCPServer | null) {
  if (draft.transport === 'stdio') return { endpoint: undefined };
  const entra = draft.oauth && draft.entraIssuer.trim();
  return {
    endpoint: draft.transport === 'openapi' ? undefined : draft.endpoint.trim(),
    ...(draft.transport === 'openapi' ? { openapi: openAPIInput(draft, current) } : {}),
    credential: draft.removeCredential ? null : draft.credential || undefined,
    oauth: draft.oauth ? oauthInput(draft) : null,
    delegation: draft.delegation
      ? { issuer: draft.delegationIssuer.trim(), audience: draft.delegationAudience.trim() }
      : null,
    delegation_private_key: draft.delegation ? draft.privateKey || undefined : undefined,
    entra_client_secret: entra ? draft.entraSecret || undefined : undefined
  };
}

type ServerRequests = { create: CreateRequest; update: MCPServerUpdate };

export function pricingTools(draft: ServerDraft, current: MCPServer | null) {
  if (draft.transport !== 'openapi') return current?.catalog.tools ?? [];
  return draft.discoveredTools
    .filter((op) => draft.selectedTools.includes(operationKey(op)))
    .map((op) => ({ name: op.tool_name }));
}

export function validateServer(draft: ServerDraft, current: MCPServer | null): Validation<ServerRequests, ServerField> {
  const tools = pricingTools(draft, current);
  const pricing =
    draft.transport === 'openapi'
      ? {
          ...draft.pricing,
          toolPrices: Object.fromEntries(
            Object.entries(draft.pricing.toolPrices).filter(([name]) => tools.some((tool) => tool.name === name))
          )
        }
      : draft.pricing;
  const prices = validateServerPricing(tools, pricing);
  const fieldErrors = {
    name: blankError(draft.name, 'Enter a name.'),
    project: current ? undefined : blankError(draft.project, 'Choose a project.'),
    ...connectionErrors(draft, !current)
  };
  if (!prices.ok) return { ok: false, fieldErrors: { ...fieldErrors, ...prices.fieldErrors } };
  return validated<ServerRequests, ServerField>(fieldErrors, () => {
    const update = {
      ...prices.value,
      name: draft.name.trim(),
      enabled: draft.enabled,
      ...connectionInput(draft, current)
    };
    const executable = draft.executable.trim();
    const digest = draft.digest.trim().toLowerCase();
    return {
      update,
      create: {
        ...update,
        project_id: draft.project,
        transport: draft.transport,
        ...(draft.transport === 'stdio' ? { stdio: { executable, digest } } : {})
      }
    };
  });
}
