import type { PromptDefinition, PublicationLabel } from './publicationApi.js';

export type PromptRenderFormat = 'canonical' | 'openai' | 'anthropic';

export type PromptRenderCurlOptions = {
  publicationId: string;
  revisionId?: string;
  label?: PublicationLabel;
  format?: PromptRenderFormat;
  variableSchema?: PromptDefinition['variable_schema'] | { properties?: Record<string, { type?: string }> } | null;
  origin?: string;
};

const DEFAULT_ORIGIN = 'https://olp.example.com';

function shellSingleQuote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

function placeholderForType(type: string | undefined, name: string): string | number | boolean {
  switch (type) {
    case 'number':
    case 'integer':
      return 0;
    case 'boolean':
      return false;
    default:
      return `<${name}>`;
  }
}

export function buildPromptRenderCurl(options: PromptRenderCurlOptions): string {
  const baseUrl = (options.origin || DEFAULT_ORIGIN).replace(/\/+$/, '');
  const url = `${baseUrl}/api/v1/prompts/${encodeURIComponent(options.publicationId)}/render`;

  const payload: Record<string, unknown> = {};
  if (options.label) {
    payload.label = options.label;
  } else if (options.revisionId) {
    payload.revision = options.revisionId;
  }
  payload.format = options.format ?? 'canonical';

  const properties = options.variableSchema?.properties ?? {};
  const keys = Object.keys(properties).sort();
  if (keys.length > 0) {
    const variables: Record<string, string | number | boolean> = {};
    for (const key of keys) {
      variables[key] = placeholderForType(properties[key]?.type, key);
    }
    payload.variables = variables;
  }

  const body = JSON.stringify(payload, null, 2);
  return [
    `curl -X POST ${shellSingleQuote(url)} \\`,
    '  -H "Authorization: Bearer $OLP_MANAGEMENT_TOKEN" \\',
    '  -H "Content-Type: application/json" \\',
    `  -d ${shellSingleQuote(body)}`
  ].join('\n');
}
