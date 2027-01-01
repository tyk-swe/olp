import type { components } from '#lib/management/schema.js';

type CreateMCPServerRequest = components['schemas']['CreateMCPServerRequest'];

export type ImportableRemoteEntry = {
  id: string;
  kind: 'remote';
  selected: boolean;
  name: string;
  endpoint: string;
  credential: string;
  hadAuthorizationHeader: boolean;
  strippedHeaderNames: string[];
  status: 'pending' | 'imported' | 'failed';
  error: string;
};

export type UnsupportedStdioEntry = { id: string; kind: 'stdio'; name: string; command: string; reason: string };

export type InvalidImportEntry = { id: string; kind: 'invalid'; name: string; reason: string };

export type ParsedMcpJsonResult =
  | { ok: true; remote: ImportableRemoteEntry[]; stdio: UnsupportedStdioEntry[]; invalid: InvalidImportEntry[] }
  | { ok: false; error: string };

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function firstNonEmptyString(record: Record<string, unknown>, keys: readonly string[]): string {
  for (const key of keys) {
    const value = record[key];
    if (typeof value === 'string' && value.trim()) return value.trim();
  }
  return '';
}

function isValidHttpUrl(value: string): boolean {
  if (!URL.canParse(value)) return false;
  const parsed = new URL(value);
  return parsed.protocol === 'https:' || parsed.protocol === 'http:';
}

/**
 * Inspects headers from an mcp.json entry without retaining secret values.
 * Secret header values are stripped immediately so they are never logged,
 * echoed into DOM attributes, or persisted in browser storage.
 */
function inspectHeaders(rawHeaders: unknown): { hadAuthorizationHeader: boolean; strippedHeaderNames: string[] } {
  if (!isRecord(rawHeaders)) {
    return { hadAuthorizationHeader: false, strippedHeaderNames: [] };
  }
  let hadAuthorizationHeader = false;
  const strippedHeaderNames: string[] = [];
  for (const [headerName, headerValue] of Object.entries(rawHeaders)) {
    if (typeof headerValue !== 'string' || !headerValue.trim()) continue;
    if (headerName.toLowerCase() === 'authorization') {
      hadAuthorizationHeader = true;
    } else {
      strippedHeaderNames.push(headerName);
    }
  }
  return { hadAuthorizationHeader, strippedHeaderNames };
}

export function parseMcpJson(raw: string): ParsedMcpJsonResult {
  const trimmed = raw.trim();
  if (!trimmed) {
    return { ok: false, error: 'Paste mcp.json contents or upload a JSON file.' };
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(trimmed);
  } catch {
    return { ok: false, error: 'Enter valid JSON. Could not parse the mcp.json document.' };
  }
  if (!isRecord(parsed)) {
    return { ok: false, error: 'Expected a JSON object containing an "mcpServers" map.' };
  }

  const mapSource = isRecord(parsed.mcpServers) ? parsed.mcpServers : isRecord(parsed.servers) ? parsed.servers : null;

  if (!mapSource) {
    return { ok: false, error: 'Could not find an "mcpServers" (or "servers") object in the JSON document.' };
  }

  const entries = Object.entries(mapSource);
  if (entries.length === 0) {
    return { ok: false, error: 'No MCP server entries were found in "mcpServers".' };
  }

  const remote: ImportableRemoteEntry[] = [];
  const stdio: UnsupportedStdioEntry[] = [];
  const invalid: InvalidImportEntry[] = [];

  entries.forEach(([rawName, config], index) => {
    const name = rawName.trim() || `server-${index + 1}`;
    const id = `${index}:${name}`;
    if (!isRecord(config)) {
      invalid.push({ id, kind: 'invalid', name, reason: 'Entry must be a JSON object.' });
      return;
    }

    const explicitTransport = firstNonEmptyString(config, ['transport', 'type']).toLowerCase();
    const command = firstNonEmptyString(config, ['command']);
    const url = firstNonEmptyString(config, ['url', 'serverUrl', 'endpoint']);

    if (explicitTransport === 'stdio' || (command && !url)) {
      stdio.push({
        id,
        kind: 'stdio',
        name,
        command: command || 'stdio',
        reason:
          'Local stdio servers require an approved executable and SHA256 digest under OLP policy. Register them individually with New server.'
      });
      return;
    }

    if (!url) {
      invalid.push({ id, kind: 'invalid', name, reason: 'Missing a remote "url" field or local "command".' });
      return;
    }

    if (explicitTransport === 'sse') {
      invalid.push({ id, kind: 'invalid', name, reason: 'SSE servers are not supported. Use a Streamable HTTP URL.' });
      return;
    }

    if (!isValidHttpUrl(url)) {
      invalid.push({ id, kind: 'invalid', name, reason: 'Remote server URL must be a valid http:// or https:// URL.' });
      return;
    }

    const { hadAuthorizationHeader, strippedHeaderNames } = inspectHeaders(config.headers);
    remote.push({
      id,
      kind: 'remote',
      selected: true,
      name: name.slice(0, 100),
      endpoint: url,
      credential: '',
      hadAuthorizationHeader,
      strippedHeaderNames,
      status: 'pending',
      error: ''
    });
  });

  return { ok: true, remote, stdio, invalid };
}

export function buildImportCreateRequest(entry: ImportableRemoteEntry, projectId: string): CreateMCPServerRequest {
  const credential = entry.credential.trim();
  return {
    name: entry.name.trim(),
    project_id: projectId,
    transport: 'streamable_http',
    endpoint: entry.endpoint.trim(),
    enabled: true,
    ...(credential ? { credential } : {}),
    oauth: null,
    delegation: null,
    unit_price: null,
    tool_prices: {},
    calls_per_minute: 60,
    max_concurrency: 8,
    per_key_calls_per_minute: 60,
    per_key_max_concurrency: 8
  };
}
