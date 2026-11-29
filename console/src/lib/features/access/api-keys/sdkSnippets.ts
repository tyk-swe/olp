import { CATALOG_SDKS } from '#lib/management/enums.js';

export type ApiKeySdk = (typeof CATALOG_SDKS)[number];
export type SdkExample =
  | { sdk: 'openai'; method: 'chat.completions' | 'responses' | 'embeddings' }
  | { sdk: 'anthropic'; method: 'messages' }
  | { sdk: 'gemini'; method: 'generateContent' };

export function sdkSnippet(
  { sdk, method }: SdkExample,
  secret: string,
  endpoint: string,
  routeSlug: string
): string {
  const key = JSON.stringify(secret);
  const model = JSON.stringify(routeSlug);
  const origin = endpoint.replace(/\/+$/, '');
  if (sdk === 'anthropic') {
    return `import Anthropic from "@anthropic-ai/sdk";\n\nconst client = new Anthropic({\n  apiKey: ${key},\n  baseURL: ${JSON.stringify(`${origin}/anthropic`)},\n  defaultHeaders: { "anthropic-version": "2023-06-01" },\n  maxRetries: 0,\n});\n\nconst message = await client.messages.create({\n  model: ${model},\n  max_tokens: 512,\n  messages: [{ role: "user", content: "Hello" }],\n});`;
  }
  if (sdk === 'gemini') {
    return `import { GoogleGenAI } from '@google/genai';\n\nconst ai = new GoogleGenAI({\n  apiKey: ${key},\n  httpOptions: {\n    baseUrl: ${JSON.stringify(`${origin}/gemini`)},\n    apiVersion: "v1beta",\n  },\n});\n\nconst response = await ai.models.${method}({\n  model: ${model},\n  contents: "Hello",\n});`;
  }
  const input =
    method === 'chat.completions'
      ? 'messages=[{"role": "user", "content": "Hello"}]'
      : 'input="Hello"';
  const store = method === 'responses' ? '\n    store=False,' : '';
  return `from openai import OpenAI\n\nclient = OpenAI(\n    api_key=${key},\n    base_url=${JSON.stringify(`${origin}/v1`)},\n    max_retries=0,\n)\n\nresponse = client.${method}.create(\n    model=${model},\n    ${input},${store}\n)`;
}
