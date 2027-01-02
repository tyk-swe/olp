import { isJsonObject, parseJson } from '#lib/editing/json.js';
import { stringifyNativeJSON } from '#lib/nativeJson.js';
import type { PlaygroundOperation } from '#lib/requestTemplates.js';
import type { PlaygroundImageAttachment, PlaygroundMessage } from './api';
import type { TranslationFormat } from './audioTranslation';
import {
  EXPORT_BASE64_PLACEHOLDER,
  inferImageMimeFromUrl,
  isDataImageUrl,
  parseDataImageUrl
} from './imageAttachments';
import { nativeDialects, nativeOperationRequest, resolveNativeOperationEndpoint } from './nativeOperation';
import type { Composer, PlaygroundSurface } from './playgroundPlan';
import type { PlaygroundResponseSchema, PlaygroundTool } from './validation';

export type ExportLanguage = 'curl' | 'python' | 'typescript';

export type AudioTranslationExportInput = {
  fileName?: string;
  prompt?: string;
  temperature?: string;
  format?: TranslationFormat;
};

export type PromptReferenceExport = {
  id: string;
  label?: 'staging' | 'production';
  revisionId?: string;
  variables?: Record<string, string>;
};

export type CodeExportInput = {
  model: string;
  surface: PlaygroundSurface;
  system?: string;
  messages: PlaygroundMessage[];
  temperature?: number;
  topP?: number;
  maxOutputTokens?: number;
  stream: boolean;
  baseUrl?: string;
  tools?: PlaygroundTool[];
  responseSchema?: PlaygroundResponseSchema;
  routing?: Record<string, unknown>;
  composer?: Composer;
  operation?: PlaygroundOperation;
  nativeDialect?: string;
  rawJson?: string;
  audio?: AudioTranslationExportInput;
  promptReference?: PromptReferenceExport;
};

type HttpAuthKind = 'bearer' | 'anthropic' | 'gemini';

type AdvancedRequestSpec = {
  path: string;
  auth: HttpAuthKind;
  headers: Record<string, string>;
  payload: Record<string, unknown>;
};

const defaultFalseRoutingKeys = new Set(['deny_data_collection', 'require_parameters', 'require_zero_data_retention']);

const nativeOnlyExportOperations = new Set<PlaygroundOperation>([
  'decision',
  'ocr',
  'search',
  'classification',
  'scoring'
]);

function effectiveMessages(input: CodeExportInput): PlaygroundMessage[] {
  if (input.messages.length > 0) return input.messages;
  return [{ role: 'user', content: 'Hello!' }];
}

function pyString(value: string): string {
  return JSON.stringify(value);
}

function pyBool(value: boolean): string {
  return value ? 'True' : 'False';
}

function pyLiteral(value: unknown, indent = 0): string {
  if (value === null || value === undefined) return 'None';
  if (typeof value === 'boolean') return pyBool(value);
  if (typeof value === 'number') return Number.isFinite(value) ? String(value) : 'None';
  if (typeof value === 'string') return pyString(value);
  const pad = ' '.repeat(indent);
  const childPad = ' '.repeat(indent + 4);
  if (Array.isArray(value)) {
    if (value.length === 0) return '[]';
    const items = value.map((item) => `${childPad}${pyLiteral(item, indent + 4)}`);
    return `[\n${items.join(',\n')}\n${pad}]`;
  }
  if (typeof value === 'object') {
    const entries = Object.entries(value as Record<string, unknown>).filter(([, v]) => v !== undefined);
    if (entries.length === 0) return '{}';
    const items = entries.map(([key, val]) => `${childPad}${pyString(key)}: ${pyLiteral(val, indent + 4)}`);
    return `{\n${items.join(',\n')}\n${pad}}`;
  }
  return 'None';
}

function shellSingleQuote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

export function compactRoutingOverrides(routing?: Record<string, unknown>): string | undefined {
  if (!routing || !isJsonObject(routing)) return undefined;
  const compacted: Record<string, unknown> = {};
  for (const [key, value] of Object.entries(routing)) {
    if (value === undefined || value === null) continue;
    if (key === 'ignore' && Array.isArray(value) && value.length === 0) continue;
    if (defaultFalseRoutingKeys.has(key) && value === false) continue;
    if (key === 'max_cost' && value === '') continue;
    if (key === 'max_price' && isJsonObject(value)) {
      const price: Record<string, unknown> = {};
      for (const [priceKey, priceVal] of Object.entries(value)) {
        if (priceVal !== undefined && priceVal !== null && priceVal !== '') {
          price[priceKey] = priceVal;
        }
      }
      if (Object.keys(price).length > 0) {
        compacted[key] = price;
      }
      continue;
    }
    compacted[key] = value;
  }
  return Object.keys(compacted).length > 0 ? JSON.stringify(compacted) : undefined;
}

function describeExportImage(att: PlaygroundImageAttachment): { isInline: boolean; mimeType: string; url: string } {
  const trimmed = att.url.trim();
  if (isDataImageUrl(trimmed)) {
    const parsed = parseDataImageUrl(trimmed);
    const mimeType = parsed?.mimeType || att.mime_type || 'image/png';
    return { isInline: true, mimeType, url: `data:${mimeType};base64,${EXPORT_BASE64_PLACEHOLDER}` };
  }
  return { isInline: false, mimeType: att.mime_type || inferImageMimeFromUrl(trimmed), url: trimmed };
}

function openaiMessageContent(msg: PlaygroundMessage): string | Array<Record<string, unknown>> {
  if (!msg.attachments?.length) return msg.content;
  const parts: Array<Record<string, unknown>> = [];
  if (msg.content) parts.push({ type: 'text', text: msg.content });
  for (const att of msg.attachments) {
    const image = describeExportImage(att);
    parts.push({ type: 'image_url', image_url: { url: image.url, ...(att.detail ? { detail: att.detail } : {}) } });
  }
  return parts;
}

function anthropicMessageContent(msg: PlaygroundMessage): string | Array<Record<string, unknown>> {
  if (!msg.attachments?.length) return msg.content;
  const blocks: Array<Record<string, unknown>> = [];
  if (msg.content) blocks.push({ type: 'text', text: msg.content });
  for (const att of msg.attachments) {
    const image = describeExportImage(att);
    blocks.push(
      image.isInline
        ? { type: 'image', source: { type: 'base64', media_type: image.mimeType, data: EXPORT_BASE64_PLACEHOLDER } }
        : { type: 'image', source: { type: 'url', url: image.url } }
    );
  }
  return blocks;
}

function geminiMessageParts(msg: PlaygroundMessage): Array<Record<string, unknown>> {
  if (!msg.attachments?.length) return [{ text: msg.content }];
  const parts: Array<Record<string, unknown>> = [];
  if (msg.content) parts.push({ text: msg.content });
  for (const att of msg.attachments) {
    const image = describeExportImage(att);
    parts.push(
      image.isInline
        ? { inlineData: { mimeType: image.mimeType, data: EXPORT_BASE64_PLACEHOLDER } }
        : { fileData: { mimeType: image.mimeType, fileUri: image.url } }
    );
  }
  return parts;
}

function openaiPayload(input: CodeExportInput): Record<string, unknown> {
  const messages: Array<{ role: string; content: string | Array<Record<string, unknown>> }> = [];
  if (input.system?.trim()) {
    messages.push({ role: 'system', content: input.system.trim() });
  }
  for (const msg of effectiveMessages(input)) {
    messages.push({ role: msg.role, content: openaiMessageContent(msg) });
  }
  return {
    model: input.model || 'your-route-slug',
    messages,
    ...(input.temperature !== undefined ? { temperature: input.temperature } : {}),
    ...(input.topP !== undefined ? { top_p: input.topP } : {}),
    ...(input.maxOutputTokens !== undefined ? { max_completion_tokens: input.maxOutputTokens } : {}),
    ...(input.tools?.length
      ? {
          tools: input.tools.map((tool) => ({
            type: 'function',
            function: {
              name: tool.name,
              ...(tool.description !== undefined ? { description: tool.description } : {}),
              parameters: tool.input_schema
            }
          }))
        }
      : {}),
    ...(input.responseSchema
      ? {
          response_format: {
            type: 'json_schema',
            json_schema: {
              name: input.responseSchema.name,
              strict: input.responseSchema.strict,
              schema: input.responseSchema.schema
            }
          }
        }
      : {}),
    ...(input.stream ? { stream: true } : {})
  };
}

function anthropicPayload(input: CodeExportInput): Record<string, unknown> {
  const messages = effectiveMessages(input)
    .filter((m) => m.role !== 'system')
    .map((m) => ({ role: m.role, content: anthropicMessageContent(m) }));
  const systemParts = [
    ...(input.system?.trim() ? [input.system.trim()] : []),
    ...effectiveMessages(input)
      .filter((m) => m.role === 'system')
      .map((m) => m.content)
  ];
  return {
    model: input.model || 'your-route-slug',
    max_tokens: input.maxOutputTokens ?? 1024,
    ...(systemParts.length > 0 ? { system: systemParts.join('\n\n') } : {}),
    messages: messages.length > 0 ? messages : [{ role: 'user', content: 'Hello!' }],
    ...(input.temperature !== undefined ? { temperature: input.temperature } : {}),
    ...(input.topP !== undefined ? { top_p: input.topP } : {}),
    ...(input.tools?.length
      ? {
          tools: input.tools.map((tool) => ({
            name: tool.name,
            ...(tool.description !== undefined ? { description: tool.description } : {}),
            input_schema: tool.input_schema
          }))
        }
      : {}),
    ...(input.responseSchema
      ? { output_config: { format: { type: 'json_schema', schema: input.responseSchema.schema } } }
      : {}),
    ...(input.stream ? { stream: true } : {})
  };
}

function geminiPayload(input: CodeExportInput): Record<string, unknown> {
  const systemParts = [
    ...(input.system?.trim() ? [input.system.trim()] : []),
    ...effectiveMessages(input)
      .filter((m) => m.role === 'system')
      .map((m) => m.content)
  ];
  const contents = effectiveMessages(input)
    .filter((m) => m.role !== 'system')
    .map((m) => ({ role: m.role === 'assistant' ? 'model' : 'user', parts: geminiMessageParts(m) }));
  const generationConfig: Record<string, unknown> = {
    ...(input.temperature !== undefined ? { temperature: input.temperature } : {}),
    ...(input.topP !== undefined ? { topP: input.topP } : {}),
    ...(input.maxOutputTokens !== undefined ? { maxOutputTokens: input.maxOutputTokens } : {}),
    ...(input.responseSchema
      ? { responseMimeType: 'application/json', responseJsonSchema: input.responseSchema.schema }
      : {})
  };
  return {
    ...(systemParts.length > 0 ? { systemInstruction: { parts: [{ text: systemParts.join('\n\n') }] } } : {}),
    contents: contents.length > 0 ? contents : [{ role: 'user', parts: [{ text: 'Hello!' }] }],
    ...(input.tools?.length
      ? {
          tools: [
            {
              functionDeclarations: input.tools.map((tool) => ({
                name: tool.name,
                ...(tool.description !== undefined ? { description: tool.description } : {}),
                parameters: tool.input_schema
              }))
            }
          ]
        }
      : {}),
    ...(Object.keys(generationConfig).length > 0 ? { generationConfig } : {})
  };
}

function parseRawObject(rawJson: string | undefined): Record<string, unknown> {
  if (!rawJson?.trim()) return {};
  const parsed = parseJson(rawJson);
  if (!parsed.ok || !isJsonObject(parsed.value)) return {};
  return parsed.value;
}

function resolveAdvancedRequest(input: CodeExportInput, route: string): AdvancedRequestSpec {
  const operation: PlaygroundOperation = input.operation ?? 'generation';
  const dialect =
    input.nativeDialect?.trim() ||
    (nativeOnlyExportOperations.has(operation) ? (nativeDialects(operation)[0] ?? '') : '');

  if (dialect) {
    const endpoint = resolveNativeOperationEndpoint(operation, dialect, route);
    const prepared = input.rawJson?.trim() ? nativeOperationRequest(input.rawJson, route, dialect) : null;
    const payload =
      prepared && prepared.ok ? parseRawObject(stringifyNativeJSON(prepared.value)) : parseRawObject(input.rawJson);
    const headers: Record<string, string> = {};
    for (const [k, v] of Object.entries(endpoint.headers)) {
      if (k.toLowerCase() !== 'content-type' && k.toLowerCase() !== 'accept') {
        headers[k] = v;
      }
    }
    return { path: endpoint.path, auth: 'bearer', headers, payload };
  }

  const raw = parseRawObject(input.rawJson);
  switch (operation) {
    case 'embeddings':
      return { path: '/v1/embeddings', auth: 'bearer', headers: {}, payload: { ...raw, model: route } };
    case 'rerank':
      return { path: '/v1/rerank', auth: 'bearer', headers: {}, payload: { ...raw, model: route } };
    case 'moderation':
      return { path: '/v1/moderations', auth: 'bearer', headers: {}, payload: { ...raw, model: route } };
    case 'token_count':
      if (input.surface === 'anthropic') {
        return {
          path: '/anthropic/v1/messages/count_tokens',
          auth: 'anthropic',
          headers: {},
          payload: { ...raw, model: route }
        };
      }
      if (input.surface === 'gemini') {
        const rest = { ...raw };
        delete rest.model;
        return {
          path: `/gemini/v1beta/models/${encodeURIComponent(route)}:countTokens`,
          auth: 'gemini',
          headers: {},
          payload: rest
        };
      }
      return { path: '/v1/responses/input_tokens', auth: 'bearer', headers: {}, payload: { ...raw, model: route } };
    default: {
      if (input.surface === 'anthropic') {
        return {
          path: '/anthropic/v1/messages',
          auth: 'anthropic',
          headers: {},
          payload: { ...raw, model: route, ...(input.stream ? { stream: true } : {}) }
        };
      }
      if (input.surface === 'gemini') {
        const method = input.stream ? 'streamGenerateContent?alt=sse' : 'generateContent';
        const rest = { ...raw };
        delete rest.model;
        delete rest.stream;
        return {
          path: `/gemini/v1beta/models/${encodeURIComponent(route)}:${method}`,
          auth: 'gemini',
          headers: {},
          payload: rest
        };
      }
      return {
        path: '/v1/chat/completions',
        auth: 'bearer',
        headers: {},
        payload: { ...raw, model: route, ...(input.stream ? { stream: true } : {}) }
      };
    }
  }
}

function generateAudioSnippet(
  language: ExportLanguage,
  input: CodeExportInput,
  baseUrl: string,
  route: string,
  routingHeader?: string
): string {
  const fileName = input.audio?.fileName?.trim() || 'audio.wav';
  const prompt = input.audio?.prompt ?? '';
  const temperature = input.audio?.temperature?.trim() ?? '';
  const format = input.audio?.format || 'json';
  const url = `${baseUrl}/v1/audio/translations`;

  if (language === 'curl') {
    const lines = [
      `curl -X POST ${url} \\`,
      '  -H "Authorization: Bearer $OLP_API_KEY" \\',
      ...(routingHeader ? [`  -H ${shellSingleQuote(`X-OLP-Routing: ${routingHeader}`)} \\`] : []),
      `  -F ${shellSingleQuote(`model=${route}`)} \\`,
      `  -F ${shellSingleQuote(`file=@${fileName}`)} \\`,
      ...(prompt !== '' ? [`  -F ${shellSingleQuote(`prompt=${prompt}`)} \\`] : []),
      ...(temperature !== '' ? [`  -F ${shellSingleQuote(`temperature=${temperature}`)} \\`] : []),
      `  -F ${shellSingleQuote(`response_format=${format}`)}`
    ];
    return lines.join('\n');
  }

  if (language === 'python') {
    const dataFields: Record<string, string> = {
      model: route,
      ...(prompt !== '' ? { prompt } : {}),
      ...(temperature !== '' ? { temperature } : {}),
      response_format: format
    };
    const headerLines = [
      '        "Authorization": f"Bearer {os.environ[\'OLP_API_KEY\']}",',
      ...(routingHeader ? [`        "X-OLP-Routing": ${pyString(routingHeader)},`] : [])
    ];
    return [
      'import os',
      'import httpx',
      '',
      `with open(${pyString(fileName)}, "rb") as audio_file:`,
      '    response = httpx.post(',
      `        ${pyString(url)},`,
      '        headers={',
      ...headerLines,
      '        },',
      `        data=${pyLiteral(dataFields, 8)},`,
      `        files={"file": (${pyString(fileName)}, audio_file)},`,
      '    )',
      'response.raise_for_status()',
      'print(response.text)'
    ].join('\n');
  }

  const headerLines = [
    "    Authorization: `Bearer ${process.env.OLP_API_KEY ?? ''}`,",
    ...(routingHeader ? [`    'X-OLP-Routing': ${JSON.stringify(routingHeader)},`] : [])
  ];
  return [
    "import { openAsBlob } from 'node:fs';",
    '',
    'const form = new FormData();',
    `form.set('model', ${JSON.stringify(route)});`,
    `form.set('file', await openAsBlob(${JSON.stringify(fileName)}), ${JSON.stringify(fileName)});`,
    ...(prompt !== '' ? [`form.set('prompt', ${JSON.stringify(prompt)});`] : []),
    ...(temperature !== '' ? [`form.set('temperature', ${JSON.stringify(temperature)});`] : []),
    `form.set('response_format', ${JSON.stringify(format)});`,
    '',
    `const response = await fetch(${JSON.stringify(url)}, {`,
    "  method: 'POST',",
    '  headers: {',
    ...headerLines,
    '  },',
    '  body: form,',
    '});',
    '',
    'console.log(await response.text());'
  ].join('\n');
}

function generateHttpJsonSnippet(
  language: ExportLanguage,
  spec: AdvancedRequestSpec,
  baseUrl: string,
  routingHeader?: string
): string {
  const url = `${baseUrl}${spec.path}`;
  const extraHeaders: Record<string, string> = {
    ...spec.headers,
    ...(routingHeader ? { 'X-OLP-Routing': routingHeader } : {})
  };

  if (language === 'curl') {
    const authHeaders =
      spec.auth === 'anthropic'
        ? ['  -H "x-api-key: $OLP_API_KEY" \\', '  -H "anthropic-version: 2023-06-01" \\']
        : spec.auth === 'gemini'
          ? ['  -H "x-goog-api-key: $OLP_API_KEY" \\']
          : ['  -H "Authorization: Bearer $OLP_API_KEY" \\'];
    const customHeaders = Object.entries(extraHeaders).map(
      ([key, value]) => `  -H ${shellSingleQuote(`${key}: ${value}`)} \\`
    );
    const body = JSON.stringify(spec.payload, null, 2);
    const urlPart = url.includes('?') ? `"${url}"` : url;
    return [
      `curl -X POST ${urlPart} \\`,
      '  -H "Content-Type: application/json" \\',
      ...authHeaders,
      ...customHeaders,
      `  -d ${shellSingleQuote(body)}`
    ].join('\n');
  }

  if (language === 'python') {
    const headerLines = [
      ...(spec.auth === 'anthropic'
        ? ['        "x-api-key": os.environ["OLP_API_KEY"],', '        "anthropic-version": "2023-06-01",']
        : spec.auth === 'gemini'
          ? ['        "x-goog-api-key": os.environ["OLP_API_KEY"],']
          : ['        "Authorization": f"Bearer {os.environ[\'OLP_API_KEY\']}",']),
      ...Object.entries(extraHeaders).map(([key, value]) => `        ${pyString(key)}: ${pyString(value)},`)
    ];
    return [
      'import os',
      'import httpx',
      '',
      'response = httpx.post(',
      `    ${pyString(url)},`,
      '    headers={',
      ...headerLines,
      '    },',
      `    json=${pyLiteral(spec.payload, 4)},`,
      ')',
      'response.raise_for_status()',
      'print(response.text)'
    ].join('\n');
  }

  const headerLines = [
    "    'Content-Type': 'application/json',",
    ...(spec.auth === 'anthropic'
      ? ["    'x-api-key': process.env.OLP_API_KEY ?? '',", "    'anthropic-version': '2023-06-01',"]
      : spec.auth === 'gemini'
        ? ["    'x-goog-api-key': process.env.OLP_API_KEY ?? '',"]
        : ["    Authorization: `Bearer ${process.env.OLP_API_KEY ?? ''}`,"]),
    ...Object.entries(extraHeaders).map(([key, value]) => `    ${JSON.stringify(key)}: ${JSON.stringify(value)},`)
  ];
  return [
    `const response = await fetch(${JSON.stringify(url)}, {`,
    "  method: 'POST',",
    '  headers: {',
    ...headerLines,
    '  },',
    `  body: JSON.stringify(${JSON.stringify(spec.payload, null, 2)}),`,
    '});',
    '',
    'console.log(await response.text());'
  ].join('\n');
}

function generateCurl(input: CodeExportInput, baseUrl: string, routingHeader?: string): string {
  const route = input.model || 'your-route-slug';
  const routingLine = routingHeader ? [`  -H ${shellSingleQuote(`X-OLP-Routing: ${routingHeader}`)} \\`] : [];
  if (input.surface === 'anthropic') {
    const body = JSON.stringify(anthropicPayload(input), null, 2);
    return [
      `curl -X POST ${baseUrl}/anthropic/v1/messages \\`,
      `  -H "Content-Type: application/json" \\`,
      `  -H "x-api-key: $OLP_API_KEY" \\`,
      `  -H "anthropic-version: 2023-06-01" \\`,
      ...routingLine,
      `  -d ${shellSingleQuote(body)}`
    ].join('\n');
  }
  if (input.surface === 'gemini') {
    const method = input.stream ? 'streamGenerateContent?alt=sse' : 'generateContent';
    const body = JSON.stringify(geminiPayload(input), null, 2);
    return [
      `curl -X POST "${baseUrl}/gemini/v1beta/models/${encodeURIComponent(route)}:${method}" \\`,
      `  -H "Content-Type: application/json" \\`,
      `  -H "x-goog-api-key: $OLP_API_KEY" \\`,
      ...routingLine,
      `  -d ${shellSingleQuote(body)}`
    ].join('\n');
  }
  const body = JSON.stringify(openaiPayload(input), null, 2);
  return [
    `curl -X POST ${baseUrl}/v1/chat/completions \\`,
    `  -H "Content-Type: application/json" \\`,
    `  -H "Authorization: Bearer $OLP_API_KEY" \\`,
    ...routingLine,
    `  -d ${shellSingleQuote(body)}`
  ].join('\n');
}

function generatePython(input: CodeExportInput, baseUrl: string, routingHeader?: string): string {
  const route = input.model || 'your-route-slug';
  if (input.surface === 'anthropic') {
    const payload = anthropicPayload(input);
    const args: string[] = [
      `    model=${pyString(route)},`,
      `    max_tokens=${payload.max_tokens as number},`,
      ...(payload.system ? [`    system=${pyString(payload.system as string)},`] : []),
      `    messages=${pyLiteral(payload.messages, 4)},`,
      ...(input.temperature !== undefined ? [`    temperature=${input.temperature},`] : []),
      ...(input.topP !== undefined ? [`    top_p=${input.topP},`] : []),
      ...(payload.tools ? [`    tools=${pyLiteral(payload.tools, 4)},`] : []),
      ...(payload.output_config ? [`    output_config=${pyLiteral(payload.output_config, 4)},`] : []),
      ...(input.stream ? [`    stream=${pyBool(true)},`] : []),
      ...(routingHeader ? [`    extra_headers=${pyLiteral({ 'X-OLP-Routing': routingHeader }, 4)},`] : [])
    ];
    return [
      'import os',
      'from anthropic import Anthropic',
      '',
      'client = Anthropic(',
      `    base_url=${pyString(`${baseUrl}/anthropic`)},`,
      '    api_key=os.environ["OLP_API_KEY"],',
      ')',
      '',
      'response = client.messages.create(',
      ...args,
      ')',
      input.stream ? 'for event in response:\n    print(event)' : 'print(response.content[0].text)'
    ].join('\n');
  }
  if (input.surface === 'gemini') {
    const payload = geminiPayload(input);
    const method = input.stream ? 'streamGenerateContent?alt=sse' : 'generateContent';
    const headersLines = routingHeader
      ? [
          '    headers={',
          '        "x-goog-api-key": os.environ["OLP_API_KEY"],',
          `        "X-OLP-Routing": ${pyString(routingHeader)},`,
          '    },'
        ]
      : ['    headers={"x-goog-api-key": os.environ["OLP_API_KEY"]},'];
    return [
      'import os',
      'import httpx',
      '',
      'response = httpx.post(',
      `    ${pyString(`${baseUrl}/gemini/v1beta/models/${encodeURIComponent(route)}:${method}`)},`,
      ...headersLines,
      `    json=${pyLiteral(payload, 4)},`,
      ')',
      'response.raise_for_status()',
      'print(response.text)'
    ].join('\n');
  }
  const payload = openaiPayload(input);
  const args: string[] = [
    `    model=${pyString(route)},`,
    `    messages=${pyLiteral(payload.messages, 4)},`,
    ...(input.temperature !== undefined ? [`    temperature=${input.temperature},`] : []),
    ...(input.topP !== undefined ? [`    top_p=${input.topP},`] : []),
    ...(input.maxOutputTokens !== undefined ? [`    max_completion_tokens=${input.maxOutputTokens},`] : []),
    ...(payload.tools ? [`    tools=${pyLiteral(payload.tools, 4)},`] : []),
    ...(payload.response_format ? [`    response_format=${pyLiteral(payload.response_format, 4)},`] : []),
    ...(input.stream ? [`    stream=${pyBool(true)},`] : []),
    ...(routingHeader ? [`    extra_headers=${pyLiteral({ 'X-OLP-Routing': routingHeader }, 4)},`] : [])
  ];
  return [
    'import os',
    'from openai import OpenAI',
    '',
    'client = OpenAI(',
    `    base_url=${pyString(`${baseUrl}/v1`)},`,
    '    api_key=os.environ["OLP_API_KEY"],',
    ')',
    '',
    'response = client.chat.completions.create(',
    ...args,
    ')',
    input.stream
      ? 'for chunk in response:\n    print(chunk.choices[0].delta.content or "", end="", flush=True)'
      : 'print(response.choices[0].message.content)'
  ].join('\n');
}

function generateTypeScript(input: CodeExportInput, baseUrl: string, routingHeader?: string): string {
  const route = input.model || 'your-route-slug';
  const sdkOptions = routingHeader
    ? `, {\n  headers: {\n    'X-OLP-Routing': ${JSON.stringify(routingHeader)},\n  },\n}`
    : '';
  if (input.surface === 'anthropic') {
    const payload = anthropicPayload(input);
    return [
      "import Anthropic from '@anthropic-ai/sdk';",
      '',
      'const client = new Anthropic({',
      `  baseURL: ${JSON.stringify(`${baseUrl}/anthropic`)},`,
      '  apiKey: process.env.OLP_API_KEY,',
      '});',
      '',
      `const response = await client.messages.create(${JSON.stringify(payload, null, 2)}${sdkOptions});`,
      input.stream
        ? 'for await (const event of response) {\n  console.log(event);\n}'
        : 'console.log(response.content);'
    ].join('\n');
  }
  if (input.surface === 'gemini') {
    const payload = geminiPayload(input);
    const method = input.stream ? 'streamGenerateContent?alt=sse' : 'generateContent';
    return [
      `const response = await fetch(${JSON.stringify(`${baseUrl}/gemini/v1beta/models/${encodeURIComponent(route)}:${method}`)}, {`,
      "  method: 'POST',",
      '  headers: {',
      "    'Content-Type': 'application/json',",
      "    'x-goog-api-key': process.env.OLP_API_KEY ?? '',",
      ...(routingHeader ? [`    'X-OLP-Routing': ${JSON.stringify(routingHeader)},`] : []),
      '  },',
      `  body: JSON.stringify(${JSON.stringify(payload, null, 2)}),`,
      '});',
      '',
      'console.log(await response.text());'
    ].join('\n');
  }
  const payload = openaiPayload(input);
  return [
    "import OpenAI from 'openai';",
    '',
    'const client = new OpenAI({',
    `  baseURL: ${JSON.stringify(`${baseUrl}/v1`)},`,
    '  apiKey: process.env.OLP_API_KEY,',
    '});',
    '',
    `const response = await client.chat.completions.create(${JSON.stringify(payload, null, 2)}${sdkOptions});`,
    input.stream
      ? "for await (const chunk of response) {\n  process.stdout.write(chunk.choices[0]?.delta?.content ?? '');\n}"
      : 'console.log(response.choices[0]?.message.content);'
  ].join('\n');
}

function buildOlpPromptObject(reference: PromptReferenceExport): Record<string, unknown> {
  const variables = reference.variables
    ? Object.fromEntries(Object.entries(reference.variables).filter(([, value]) => value !== ''))
    : undefined;
  return {
    id: reference.id,
    ...(reference.label ? { label: reference.label } : { revision_id: reference.revisionId ?? '' }),
    ...(variables && Object.keys(variables).length > 0 ? { variables } : {})
  };
}

function resolvePromptReferenceRequest(input: CodeExportInput, route: string): AdvancedRequestSpec {
  const olpPrompt = buildOlpPromptObject(input.promptReference!);
  if (input.surface === 'anthropic') {
    const payload = anthropicPayload(input);
    delete payload.system;
    delete payload.messages;
    return {
      path: '/anthropic/v1/messages',
      auth: 'anthropic',
      headers: {},
      payload: { ...payload, model: route, olp_prompt: olpPrompt }
    };
  }
  if (input.surface === 'gemini') {
    const payload = geminiPayload(input);
    delete payload.systemInstruction;
    delete payload.contents;
    const method = input.stream ? 'streamGenerateContent?alt=sse' : 'generateContent';
    return {
      path: `/gemini/v1beta/models/${encodeURIComponent(route)}:${method}`,
      auth: 'gemini',
      headers: {},
      payload: { olp_prompt: olpPrompt, ...payload }
    };
  }
  const payload = openaiPayload(input);
  delete payload.messages;
  return {
    path: '/v1/chat/completions',
    auth: 'bearer',
    headers: {},
    payload: { ...payload, model: route, olp_prompt: olpPrompt }
  };
}

export function generateCodeSnippet(language: ExportLanguage, input: CodeExportInput): string {
  const baseUrl = (
    input.baseUrl || (typeof window !== 'undefined' ? window.location.origin : 'https://gateway.example.com')
  ).replace(/\/+$/, '');
  const route = input.model.trim() || 'your-route-slug';
  const routingHeader = compactRoutingOverrides(input.routing);

  if (input.composer === 'advanced') {
    if (input.operation === 'translation') {
      return generateAudioSnippet(language, input, baseUrl, route, routingHeader);
    }
    const spec = resolveAdvancedRequest(input, route);
    return generateHttpJsonSnippet(language, spec, baseUrl, routingHeader);
  }

  if (input.promptReference) {
    const spec = resolvePromptReferenceRequest(input, route);
    return generateHttpJsonSnippet(language, spec, baseUrl, routingHeader);
  }

  switch (language) {
    case 'curl':
      return generateCurl(input, baseUrl, routingHeader);
    case 'python':
      return generatePython(input, baseUrl, routingHeader);
    case 'typescript':
      return generateTypeScript(input, baseUrl, routingHeader);
  }
}
