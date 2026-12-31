import { isJsonObject } from '#lib/editing/json.js';
import { captureResult } from '#lib/editing/result.js';
import { formProblem, type Validation } from '#lib/editing/validation.js';
import { gatewayFetch } from '#lib/management/gateway.js';
import { createHeaders, errorMessage } from '#lib/management/http.js';
import {
  NativeNumber,
  nativeObject,
  parseNativeJSON,
  stringifyNativeJSON,
  type NativeObject
} from '#lib/nativeJson.js';
import { getProviderResourceContracts } from './api';
import {
  isGatewayResourceId,
  readBoundedResponseBytes,
  resourceKindPattern,
  ResourceRequestError,
  stableNativeStringify
} from './lifecycle';

export type NativeEndpoint = {
  operation: string;
  surface: string;
  kind: string;
  action: string;
  method: 'GET' | 'POST' | 'PATCH' | 'DELETE';
  pattern: string;
  ancestors: string[];
  metered: boolean;
};
export type NativeResourceRequest = {
  endpoint: NativeEndpoint;
  apiKey: string;
  route: string;
  id: string;
  parents: string[];
  body: string;
  query: string;
  multipart: boolean;
  files: File[];
};
export type PreparedNativeResourceRequest = {
  endpoint: NativeEndpoint;
  apiKey: string;
  route: string;
  path: string;
  body: string | FormData | undefined;
  bodyFingerprint: string;
  files: File[];
};
export type NativeResourceResult = { text: string; resourceId: string | null; download?: Blob };
export type NativeEndpointCapabilities = {
  writesBody: boolean;
  requiresMultipart: boolean;
  supportsMultipart: boolean;
  multipart: boolean;
  requiresRoute: boolean;
};

export const nativeResourceByteLimit = 64 * 1024 * 1024;

export function nativeEndpointKey(endpoint: NativeEndpoint): string {
  return `${endpoint.method} ${endpoint.pattern}`;
}

export function nativeEndpointCapabilities(
  endpoint: NativeEndpoint | null | undefined,
  upload = false
): NativeEndpointCapabilities {
  const writesBody = endpoint?.method === 'POST' || endpoint?.method === 'PATCH';
  const requiresMultipart = endpoint?.operation === 'skill' && endpoint.action === 'create';
  const supportsMultipart = requiresMultipart || (endpoint?.kind === 'container_file' && endpoint.action === 'create');
  const multipart = requiresMultipart || (supportsMultipart && upload);
  const requiresRoute = endpoint?.action === 'create' && endpoint.ancestors.length === 0;
  return { writesBody, requiresMultipart, supportsMultipart, multipart, requiresRoute };
}

const actionMethods: Record<string, NativeEndpoint['method']> = {
  create: 'POST',
  list: 'GET',
  get: 'GET',
  update: 'POST',
  patch: 'PATCH',
  delete: 'DELETE',
  cancel: 'POST',
  content: 'GET'
};
const segmentPattern = /^(?:[A-Za-z0-9_-]+|\{(?:id|parent[01])\})$/;
const gatewayPrefixes = ['/v1/', '/native/', '/anthropic/', '/gemini/', '/bedrock/', '/cohere/', '/openai/'];

function validEndpoint(endpoint: NativeEndpoint): boolean {
  if (
    endpoint.operation === 'agent_resource' ||
    !resourceKindPattern.test(endpoint.operation) ||
    !resourceKindPattern.test(endpoint.surface) ||
    actionMethods[endpoint.action] !== endpoint.method ||
    !resourceKindPattern.test(endpoint.kind) ||
    endpoint.ancestors.length > 2 ||
    !endpoint.ancestors.every((kind) => resourceKindPattern.test(kind)) ||
    !gatewayPrefixes.some((prefix) => endpoint.pattern.startsWith(prefix)) ||
    endpoint.pattern.startsWith('//')
  )
    return false;
  const segments = endpoint.pattern.split('/').slice(1);
  if (!segments.length || !segments.every((segment) => segmentPattern.test(segment))) return false;
  const placeholders = segments.filter((segment) => segment.startsWith('{'));
  const expected = [
    ...endpoint.ancestors.map((_, index) => `{parent${index}}`),
    ...(endpoint.action !== 'create' && endpoint.action !== 'list' ? ['{id}'] : [])
  ];
  return (
    placeholders.length === expected.length &&
    expected.every((name) => placeholders.filter((value) => value === name).length === 1)
  );
}

function parseNativeEndpoint(value: unknown): NativeEndpoint | null {
  if (!isJsonObject(value)) return null;
  const { operation, surface, kind, action, method, pattern, metered } = value;
  const ancestors = value.ancestors ?? [];
  if (
    typeof operation !== 'string' ||
    typeof surface !== 'string' ||
    typeof kind !== 'string' ||
    typeof action !== 'string' ||
    typeof pattern !== 'string' ||
    typeof metered !== 'boolean' ||
    !Array.isArray(ancestors) ||
    !ancestors.every((item): item is string => typeof item === 'string')
  )
    return null;
  const expectedMethod = Object.hasOwn(actionMethods, action) ? actionMethods[action] : undefined;
  if (!expectedMethod || method !== expectedMethod) return null;
  const endpoint: NativeEndpoint = {
    operation,
    surface,
    kind,
    action,
    method: expectedMethod,
    pattern,
    ancestors,
    metered
  };
  return validEndpoint(endpoint) ? endpoint : null;
}

export async function listNativeEndpoints(signal?: AbortSignal): Promise<NativeEndpoint[]> {
  const contracts = await getProviderResourceContracts(signal);
  if (!Array.isArray(contracts.endpoints)) return [];
  return contracts.endpoints.map(parseNativeEndpoint).filter((entry): entry is NativeEndpoint => entry !== null);
}

function gatewayId(kind: string, value: string): Validation<string, never> {
  const id = value.trim().toLowerCase();
  if (!isGatewayResourceId(kind, id)) return formProblem(`Enter a gateway ${kind.replaceAll('_', ' ')} ID.`);
  return { ok: true, value: id };
}

export function nativeResourcePath(endpoint: NativeEndpoint, id: string, parents: string[]): Validation<string, never> {
  if (!validEndpoint(endpoint)) return formProblem('Choose a registered lifecycle endpoint.');
  let path = endpoint.pattern;
  for (const [index, kind] of endpoint.ancestors.entries()) {
    const parentId = gatewayId(kind, parents[index] ?? '');
    if (!parentId.ok) return parentId;
    path = path.replace(`{parent${index}}`, encodeURIComponent(parentId.value));
  }
  if (!path.includes('{id}')) return { ok: true, value: path };
  const resourceId = gatewayId(endpoint.kind, id);
  if (!resourceId.ok) return resourceId;
  return { ok: true, value: path.replace('{id}', encodeURIComponent(resourceId.value)) };
}

function queryParameters(raw: string): Validation<URLSearchParams, never> {
  const parsed = captureResult(() => parseNativeJSON(raw.trim() || '{}'));
  if (!parsed.ok) {
    return formProblem(errorMessage(parsed.error, 'Query parameters must be a JSON object of string values.'));
  }
  if (!nativeObject(parsed.value)) return formProblem('Query parameters must be a JSON object of string values.');
  const value = parsed.value;
  const entries: [string, string][] = [];
  for (const name of Object.keys(value).sort()) {
    if (!name || /[\r\n]/.test(name) || name.includes('\0')) return formProblem('Enter a valid query parameter name.');
    const item = value[name];
    for (const part of Array.isArray(item) ? item : [item]) {
      if (typeof part === 'string') {
        entries.push([name, part]);
      } else if (typeof part === 'boolean' || part instanceof NativeNumber) {
        entries.push([name, stringifyNativeJSON(part)]);
      } else {
        return formProblem('Query parameter values must be strings, numbers, booleans, or arrays of them.');
      }
    }
  }
  const params = new URLSearchParams(entries);
  if (params.toString().length > 16384) return formProblem('Query parameters are too large.');
  return { ok: true, value: params };
}

function multipartBody(
  request: NativeResourceRequest,
  value: NativeObject,
  rawBytes: number,
  encoder: TextEncoder
): Validation<FormData, never> {
  const endpoint = request.endpoint;
  if (endpoint.action !== 'create' || (endpoint.operation !== 'skill' && endpoint.kind !== 'container_file'))
    return formProblem('This endpoint does not accept multipart file uploads.');
  if (!request.files.length || request.files.length > 64) return formProblem('Choose 1–64 files to upload.');
  if (endpoint.kind === 'container_file' && (request.files.length !== 1 || Object.keys(value).length > 0)) {
    return formProblem('A container upload requires one file and an empty JSON body.');
  }
  let total = rawBytes;
  for (const file of request.files) {
    const name = file.webkitRelativePath || file.name;
    if (!name || name.length > 4096 || file.type.length > 256 || /[\r\n]/.test(name) || name.includes('\0'))
      return formProblem('Choose files with bounded, valid filenames.');
    total += file.size + encoder.encode(name).byteLength + 512;
  }
  if (total > nativeResourceByteLimit) return formProblem('Uploads are limited to 64 MiB in this console.');
  const form = new FormData();
  for (const name of Object.keys(value).sort()) {
    const field = value[name];
    if (name === 'file' || name === 'files[]' || typeof field !== 'string') {
      return formProblem('Multipart metadata must contain string fields; choose files using the file picker.');
    }
    form.append(name, field);
  }
  const fieldName = endpoint.kind === 'container_file' ? 'file' : 'files[]';
  for (const file of request.files) form.append(fieldName, file, file.webkitRelativePath || file.name);
  return { ok: true, value: form };
}

function requestBody(
  request: NativeResourceRequest
): Validation<{ body: string | FormData | undefined; fingerprint: string }, never> {
  const endpoint = request.endpoint;
  if (endpoint.method !== 'POST' && endpoint.method !== 'PATCH')
    return { ok: true, value: { body: undefined, fingerprint: '' } };
  if (endpoint.action === 'cancel' && !request.body.trim())
    return { ok: true, value: { body: undefined, fingerprint: '' } };
  const parsed = captureResult(() => parseNativeJSON(request.body.trim() || '{}'));
  if (!parsed.ok) {
    return formProblem(errorMessage(parsed.error, 'The resource body must be a JSON object.'));
  }
  if (!nativeObject(parsed.value)) return formProblem('The resource body must be a JSON object.');
  const raw = stringifyNativeJSON(parsed.value);
  const encoder = new TextEncoder();
  const rawBytes = encoder.encode(raw).byteLength;
  if (rawBytes > nativeResourceByteLimit) return formProblem('The resource body is too large.');
  const fingerprint = `\n${stableNativeStringify(parsed.value)}`;
  if (!request.multipart) {
    if (endpoint.operation === 'skill' && endpoint.action === 'create')
      return formProblem('Skill creation requires multipart files.');
    return { ok: true, value: { body: raw, fingerprint } };
  }
  const form = multipartBody(request, parsed.value, rawBytes, encoder);
  if (!form.ok) return form;
  return { ok: true, value: { body: form.value, fingerprint } };
}

export function prepareNativeResourceRequest(
  request: NativeResourceRequest
): Validation<PreparedNativeResourceRequest, never> {
  const apiKey = request.apiKey.trim();
  if (!apiKey) return formProblem('Enter an inference API key.');
  const endpoint = request.endpoint;
  const base = nativeResourcePath(endpoint, request.id, request.parents);
  if (!base.ok) return base;
  const route = request.route.trim();
  if (endpoint.action === 'create' && !endpoint.ancestors.length && !route)
    return formProblem('Choose a published route for resource creation.');
  const query = queryParameters(request.query);
  if (!query.ok) return query;
  const body = requestBody(request);
  if (!body.ok) return body;
  return {
    ok: true,
    value: {
      endpoint,
      apiKey,
      route,
      path: base.value + (query.value.size ? `?${query.value}` : ''),
      body: body.value.body,
      bodyFingerprint: body.value.fingerprint,
      files: body.value.body instanceof FormData ? [...request.files] : []
    }
  };
}

export async function nativeResourceFingerprint(prepared: PreparedNativeResourceRequest): Promise<string> {
  const files = await Promise.all(
    prepared.files.map(async (file) => {
      const digest = await crypto.subtle.digest('SHA-256', await file.arrayBuffer());
      return [
        file.webkitRelativePath || file.name,
        file.type,
        file.size,
        Array.from(new Uint8Array(digest), (byte) => byte.toString(16).padStart(2, '0')).join('')
      ] as const;
    })
  );
  return JSON.stringify([prepared.endpoint.method, prepared.path, prepared.route, prepared.bodyFingerprint, files]);
}

export async function runNativeResourceRequest(
  prepared: PreparedNativeResourceRequest,
  options: { submissionKey?: string; signal?: AbortSignal } = {}
): Promise<NativeResourceResult> {
  const { endpoint, apiKey, route, path, body } = prepared;
  const headers: Record<string, string> = {
    Authorization: `Bearer ${apiKey}`,
    ...(route ? { 'X-OLP-Route': route } : {}),
    ...(endpoint.method !== 'GET' && options.submissionKey ? createHeaders(options.submissionKey) : {}),
    ...(typeof body === 'string' ? { 'Content-Type': 'application/json' } : {})
  };
  const response = await gatewayFetch(path, { method: endpoint.method, headers, body, signal: options.signal });
  const bytes = await readBoundedResponseBytes(response);
  const resourceId = response.headers.get('X-OLP-Resource-ID');
  const { action, metered } = endpoint;
  if (!response.ok)
    throw new ResourceRequestError(
      `Resource request failed (HTTP ${response.status}). ${new TextDecoder().decode(bytes.slice(0, 2048))}`,
      resourceId,
      metered &&
        (action === 'update' || action === 'patch') &&
        response.headers.get('X-OLP-Mutation-Status') === 'not_accepted'
    );
  if (action === 'content')
    return { text: '', resourceId, download: new Blob([bytes], { type: 'application/octet-stream' }) };
  return { text: new TextDecoder().decode(bytes), resourceId };
}
