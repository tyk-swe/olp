import { CATALOG_SDKS } from '#lib/management/enums.js';

export type ApiKeySdk = (typeof CATALOG_SDKS)[number];
export type SdkExample =
  | { sdk: 'openai'; method: 'chat.completions' | 'responses' | 'embeddings' }
  | { sdk: 'anthropic'; method: 'messages' }
  | { sdk: 'gemini'; method: 'generateContent' };

export type SnippetTarget =
  | 'curl'
  | 'openai-python'
  | 'openai-ts'
  | 'anthropic-ts'
  | 'anthropic-python'
  | 'gemini-ts'
  | 'langchain'
  | 'vercel-ai';

export type SnippetOption = { target: SnippetTarget; label: string; example: SdkExample };

export const DEFAULT_API_KEY_PLACEHOLDER = '$OLP_API_KEY';

export const SNIPPET_TARGET_LABELS: Record<SnippetTarget, string> = {
  curl: 'cURL',
  'openai-python': 'OpenAI Python',
  'openai-ts': 'OpenAI TypeScript',
  'anthropic-ts': 'Anthropic TypeScript',
  'anthropic-python': 'Anthropic Python',
  'gemini-ts': 'Gemini TypeScript',
  langchain: 'LangChain',
  'vercel-ai': 'Vercel AI SDK'
};

const TARGET_ORDER: readonly SnippetTarget[] = [
  'curl',
  'openai-python',
  'openai-ts',
  'anthropic-ts',
  'anthropic-python',
  'gemini-ts',
  'langchain',
  'vercel-ai'
];

export function defaultTargetForExample(example: SdkExample): SnippetTarget {
  if (example.sdk === 'anthropic') return 'anthropic-ts';
  if (example.sdk === 'gemini') return 'gemini-ts';
  return 'openai-python';
}

export function targetsForExample(example: SdkExample): readonly SnippetTarget[] {
  if (example.sdk === 'anthropic') {
    return ['curl', 'anthropic-ts', 'anthropic-python'];
  }
  if (example.sdk === 'gemini') {
    return ['curl', 'gemini-ts'];
  }
  if (example.method === 'embeddings') {
    return ['curl', 'openai-python', 'openai-ts'];
  }
  return ['curl', 'openai-python', 'openai-ts', 'langchain', 'vercel-ai'];
}

export function targetsForExamples(examples: readonly SdkExample[]): SnippetOption[] {
  const byTarget = new Map<SnippetTarget, SdkExample>();
  for (const example of examples) {
    for (const target of targetsForExample(example)) {
      if (!byTarget.has(target)) {
        byTarget.set(target, example);
      }
    }
  }
  return TARGET_ORDER.flatMap((target) => {
    const example = byTarget.get(target);
    if (!example) return [];
    return [{ target, label: SNIPPET_TARGET_LABELS[target], example }];
  });
}

export function gatewayBaseUrl(example: SdkExample, endpoint: string): string {
  const origin = endpoint.replace(/\/+$/, '');
  if (example.sdk === 'anthropic') return `${origin}/anthropic`;
  if (example.sdk === 'gemini') return `${origin}/gemini`;
  return `${origin}/v1`;
}

function shellQuote(value: string): string {
  return `'${value.replace(/'/g, `'\\''`)}'`;
}

function curlAuthHeader(headerName: string, secret: string, prefix = ''): string {
  if (secret === DEFAULT_API_KEY_PLACEHOLDER) {
    return `"${headerName}: ${prefix}${DEFAULT_API_KEY_PLACEHOLDER}"`;
  }
  return shellQuote(`${headerName}: ${prefix}${secret}`);
}

function curlSnippet(example: SdkExample, secret: string, endpoint: string, routeSlug: string): string {
  const origin = endpoint.replace(/\/+$/, '');
  if (example.sdk === 'anthropic') {
    const payload = JSON.stringify({
      model: routeSlug,
      max_tokens: 512,
      messages: [{ role: 'user', content: 'Hello' }]
    });
    return [
      `curl ${shellQuote(`${origin}/anthropic/v1/messages`)} \\`,
      `  -H 'Content-Type: application/json' \\`,
      `  -H ${curlAuthHeader('x-api-key', secret)} \\`,
      `  -H 'anthropic-version: 2023-06-01' \\`,
      `  -d ${shellQuote(payload)}`
    ].join('\n');
  }
  if (example.sdk === 'gemini') {
    const url = `${origin}/gemini/v1beta/models/${encodeURIComponent(routeSlug)}:${example.method}`;
    const payload = JSON.stringify({ contents: [{ role: 'user', parts: [{ text: 'Hello' }] }] });
    return [
      `curl ${shellQuote(url)} \\`,
      `  -H 'Content-Type: application/json' \\`,
      `  -H ${curlAuthHeader('x-goog-api-key', secret)} \\`,
      `  -d ${shellQuote(payload)}`
    ].join('\n');
  }
  const path = example.method.replace('.', '/');
  const payload =
    example.method === 'chat.completions'
      ? JSON.stringify({ model: routeSlug, messages: [{ role: 'user', content: 'Hello' }] })
      : JSON.stringify({ model: routeSlug, input: 'Hello' });
  return [
    `curl ${shellQuote(`${origin}/v1/${path}`)} \\`,
    `  -H 'Content-Type: application/json' \\`,
    `  -H ${curlAuthHeader('Authorization', secret, 'Bearer ')} \\`,
    `  -d ${shellQuote(payload)}`
  ].join('\n');
}

export function sdkSnippet(
  example: SdkExample,
  secret: string | undefined,
  endpoint: string,
  routeSlug: string,
  target: SnippetTarget = defaultTargetForExample(example)
): string {
  const resolvedSecret = secret || DEFAULT_API_KEY_PLACEHOLDER;
  const key = JSON.stringify(resolvedSecret);
  const model = JSON.stringify(routeSlug);
  const baseUrl = gatewayBaseUrl(example, endpoint);
  const baseUrlLiteral = JSON.stringify(baseUrl);

  if (target === 'curl') {
    return curlSnippet(example, resolvedSecret, endpoint, routeSlug);
  }
  if (target === 'anthropic-ts') {
    return `import Anthropic from "@anthropic-ai/sdk";\n\nconst client = new Anthropic({\n  apiKey: ${key},\n  baseURL: ${baseUrlLiteral},\n});\n\nconst message = await client.messages.create({\n  model: ${model},\n  max_tokens: 512,\n  messages: [{ role: "user", content: "Hello" }],\n});`;
  }
  if (target === 'anthropic-python') {
    return `from anthropic import Anthropic\n\nclient = Anthropic(\n    api_key=${key},\n    base_url=${baseUrlLiteral},\n)\n\nmessage = client.messages.create(\n    model=${model},\n    max_tokens=512,\n    messages=[{"role": "user", "content": "Hello"}],\n)`;
  }
  if (target === 'gemini-ts') {
    const method = example.sdk === 'gemini' ? example.method : 'generateContent';
    return `import { GoogleGenAI } from '@google/genai';\n\nconst ai = new GoogleGenAI({\n  apiKey: ${key},\n  httpOptions: {\n    baseUrl: ${baseUrlLiteral},\n  },\n});\n\nconst response = await ai.models.${method}({\n  model: ${model},\n  contents: "Hello",\n});`;
  }
  if (target === 'openai-ts') {
    const method = example.sdk === 'openai' ? example.method : 'chat.completions';
    const input = method === 'chat.completions' ? 'messages: [{ role: "user", content: "Hello" }]' : 'input: "Hello"';
    return `import OpenAI from "openai";\n\nconst client = new OpenAI({\n  apiKey: ${key},\n  baseURL: ${baseUrlLiteral},\n});\n\nconst response = await client.${method}.create({\n  model: ${model},\n  ${input},\n});`;
  }
  if (target === 'langchain') {
    const responsesOption =
      example.sdk === 'openai' && example.method === 'responses' ? '\n  useResponsesApi: true,' : '';
    return `import { ChatOpenAI } from "@langchain/openai";\n\nconst model = new ChatOpenAI({\n  model: ${model},\n  apiKey: ${key},${responsesOption}\n  configuration: {\n    baseURL: ${baseUrlLiteral},\n  },\n});\n\nconst response = await model.invoke("Hello");`;
  }
  if (target === 'vercel-ai') {
    const modelCall =
      example.sdk === 'openai' && example.method === 'responses'
        ? `openai.responses(${model})`
        : `openai.chat(${model})`;
    return `import { createOpenAI } from "@ai-sdk/openai";\nimport { generateText } from "ai";\n\nconst openai = createOpenAI({\n  apiKey: ${key},\n  baseURL: ${baseUrlLiteral},\n});\n\nconst { text } = await generateText({\n  model: ${modelCall},\n  prompt: "Hello",\n});`;
  }
  const method = example.sdk === 'openai' ? example.method : 'chat.completions';
  const input = method === 'chat.completions' ? 'messages=[{"role": "user", "content": "Hello"}]' : 'input="Hello"';
  return `from openai import OpenAI\n\nclient = OpenAI(\n    api_key=${key},\n    base_url=${baseUrlLiteral},\n)\n\nresponse = client.${method}.create(\n    model=${model},\n    ${input},\n)`;
}
