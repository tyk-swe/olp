import type { PlaygroundMessage } from './api';
import type { PlaygroundSurface } from './playgroundPlan';

export type ExportLanguage = 'curl' | 'python' | 'typescript';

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
};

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

function shellSingleQuote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

function openaiPayload(input: CodeExportInput): Record<string, unknown> {
  const messages: Array<{ role: string; content: string }> = [];
  if (input.system?.trim()) {
    messages.push({ role: 'system', content: input.system.trim() });
  }
  for (const msg of effectiveMessages(input)) {
    messages.push({ role: msg.role, content: msg.content });
  }
  return {
    model: input.model || 'your-route-slug',
    messages,
    ...(input.temperature !== undefined ? { temperature: input.temperature } : {}),
    ...(input.topP !== undefined ? { top_p: input.topP } : {}),
    ...(input.maxOutputTokens !== undefined ? { max_completion_tokens: input.maxOutputTokens } : {}),
    ...(input.stream ? { stream: true } : {})
  };
}

function anthropicPayload(input: CodeExportInput): Record<string, unknown> {
  const messages = effectiveMessages(input)
    .filter((m) => m.role !== 'system')
    .map((m) => ({ role: m.role, content: m.content }));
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
    .map((m) => ({ role: m.role === 'assistant' ? 'model' : 'user', parts: [{ text: m.content }] }));
  const generationConfig: Record<string, unknown> = {
    ...(input.temperature !== undefined ? { temperature: input.temperature } : {}),
    ...(input.topP !== undefined ? { topP: input.topP } : {}),
    ...(input.maxOutputTokens !== undefined ? { maxOutputTokens: input.maxOutputTokens } : {})
  };
  return {
    ...(systemParts.length > 0 ? { systemInstruction: { parts: [{ text: systemParts.join('\n\n') }] } } : {}),
    contents: contents.length > 0 ? contents : [{ role: 'user', parts: [{ text: 'Hello!' }] }],
    ...(Object.keys(generationConfig).length > 0 ? { generationConfig } : {})
  };
}

function generateCurl(input: CodeExportInput, baseUrl: string): string {
  const route = input.model || 'your-route-slug';
  if (input.surface === 'anthropic') {
    const body = JSON.stringify(anthropicPayload(input), null, 2);
    return [
      `curl -X POST ${baseUrl}/v1/messages \\`,
      `  -H "Content-Type: application/json" \\`,
      `  -H "x-api-key: $OLP_API_KEY" \\`,
      `  -H "anthropic-version: 2023-06-01" \\`,
      `  -d ${shellSingleQuote(body)}`
    ].join('\n');
  }
  if (input.surface === 'gemini') {
    const method = input.stream ? 'streamGenerateContent?alt=sse' : 'generateContent';
    const body = JSON.stringify(geminiPayload(input), null, 2);
    return [
      `curl -X POST "${baseUrl}/v1beta/models/${encodeURIComponent(route)}:${method}" \\`,
      `  -H "Content-Type: application/json" \\`,
      `  -H "x-goog-api-key: $OLP_API_KEY" \\`,
      `  -d ${shellSingleQuote(body)}`
    ].join('\n');
  }
  const body = JSON.stringify(openaiPayload(input), null, 2);
  return [
    `curl -X POST ${baseUrl}/v1/chat/completions \\`,
    `  -H "Content-Type: application/json" \\`,
    `  -H "Authorization: Bearer $OLP_API_KEY" \\`,
    `  -d ${shellSingleQuote(body)}`
  ].join('\n');
}

function generatePython(input: CodeExportInput, baseUrl: string): string {
  const route = input.model || 'your-route-slug';
  if (input.surface === 'anthropic') {
    const payload = anthropicPayload(input);
    const args: string[] = [
      `    model=${pyString(route)},`,
      `    max_tokens=${payload.max_tokens as number},`,
      ...(payload.system ? [`    system=${pyString(payload.system as string)},`] : []),
      `    messages=${JSON.stringify(payload.messages, null, 4).replaceAll('\n', '\n    ')},`,
      ...(input.temperature !== undefined ? [`    temperature=${input.temperature},`] : []),
      ...(input.topP !== undefined ? [`    top_p=${input.topP},`] : []),
      ...(input.stream ? [`    stream=${pyBool(true)},`] : [])
    ];
    return [
      'import os',
      'from anthropic import Anthropic',
      '',
      'client = Anthropic(',
      `    base_url=${pyString(baseUrl)},`,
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
    return [
      'import os',
      'import httpx',
      '',
      'response = httpx.post(',
      `    ${pyString(`${baseUrl}/v1beta/models/${encodeURIComponent(route)}:${method}`)},`,
      '    headers={"x-goog-api-key": os.environ["OLP_API_KEY"]},',
      `    json=${JSON.stringify(payload, null, 4).replaceAll('\n', '\n    ')},`,
      ')',
      'response.raise_for_status()',
      'print(response.text)'
    ].join('\n');
  }
  const payload = openaiPayload(input);
  const args: string[] = [
    `    model=${pyString(route)},`,
    `    messages=${JSON.stringify(payload.messages, null, 4).replaceAll('\n', '\n    ')},`,
    ...(input.temperature !== undefined ? [`    temperature=${input.temperature},`] : []),
    ...(input.topP !== undefined ? [`    top_p=${input.topP},`] : []),
    ...(input.maxOutputTokens !== undefined ? [`    max_completion_tokens=${input.maxOutputTokens},`] : []),
    ...(input.stream ? [`    stream=${pyBool(true)},`] : [])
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

function generateTypeScript(input: CodeExportInput, baseUrl: string): string {
  const route = input.model || 'your-route-slug';
  if (input.surface === 'anthropic') {
    const payload = anthropicPayload(input);
    return [
      "import Anthropic from '@anthropic-ai/sdk';",
      '',
      'const client = new Anthropic({',
      `  baseURL: ${JSON.stringify(baseUrl)},`,
      '  apiKey: process.env.OLP_API_KEY,',
      '});',
      '',
      `const response = await client.messages.create(${JSON.stringify(payload, null, 2)});`,
      input.stream
        ? 'for await (const event of response) {\n  console.log(event);\n}'
        : 'console.log(response.content);'
    ].join('\n');
  }
  if (input.surface === 'gemini') {
    const payload = geminiPayload(input);
    const method = input.stream ? 'streamGenerateContent?alt=sse' : 'generateContent';
    return [
      `const response = await fetch(${JSON.stringify(`${baseUrl}/v1beta/models/${encodeURIComponent(route)}:${method}`)}, {`,
      "  method: 'POST',",
      '  headers: {',
      "    'Content-Type': 'application/json',",
      "    'x-goog-api-key': process.env.OLP_API_KEY ?? '',",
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
    `const response = await client.chat.completions.create(${JSON.stringify(payload, null, 2)});`,
    input.stream
      ? "for await (const chunk of response) {\n  process.stdout.write(chunk.choices[0]?.delta?.content ?? '');\n}"
      : 'console.log(response.choices[0]?.message.content);'
  ].join('\n');
}

export function generateCodeSnippet(language: ExportLanguage, input: CodeExportInput): string {
  const baseUrl = (
    input.baseUrl || (typeof window !== 'undefined' ? window.location.origin : 'https://gateway.example.com')
  ).replace(/\/+$/, '');
  switch (language) {
    case 'curl':
      return generateCurl(input, baseUrl);
    case 'python':
      return generatePython(input, baseUrl);
    case 'typescript':
      return generateTypeScript(input, baseUrl);
  }
}
