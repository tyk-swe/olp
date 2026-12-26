import { runInNewContext } from 'node:vm';
import { describe, expect, it, vi } from 'vitest';
import {
  DEFAULT_API_KEY_PLACEHOLDER,
  gatewayBaseUrl,
  sdkSnippet,
  targetsForExample,
  targetsForExamples
} from './sdkSnippets';

describe('API key SDK snippets', () => {
  const secret = 'key "quoted"';
  const endpoint = 'https://gateway.example.test';
  const route = 'route "quoted"';

  it('configures and calls the Anthropic client', async () => {
    const construct = vi.fn();
    const create = vi.fn().mockResolvedValue({});
    class Anthropic {
      messages = { create };

      constructor(options: { apiKey: string; baseURL: string }) {
        construct(options);
      }
    }
    const source = sdkSnippet({ sdk: 'anthropic', method: 'messages' }, secret, `${endpoint}/`, route).replace(
      /^import[^\n]+\n/,
      ''
    );
    const run = runInNewContext(`(async (Anthropic) => { ${source} })`) as (client: typeof Anthropic) => Promise<void>;
    await run(Anthropic);
    expect(construct).toHaveBeenCalledWith({ apiKey: secret, baseURL: `${endpoint}/anthropic` });
    expect(create).toHaveBeenCalledWith({
      model: route,
      max_tokens: 512,
      messages: [{ role: 'user', content: 'Hello' }]
    });
  });

  it('configures and calls the Gemini client', async () => {
    const construct = vi.fn();
    const generateContent = vi.fn().mockResolvedValue({});
    class GoogleGenAI {
      models = { generateContent };

      constructor(options: { apiKey: string; httpOptions: { baseUrl: string } }) {
        construct(options);
      }
    }
    const source = sdkSnippet({ sdk: 'gemini', method: 'generateContent' }, secret, `${endpoint}/`, route).replace(
      /^import[^\n]+\n/,
      ''
    );
    const run = runInNewContext(`(async (GoogleGenAI) => { ${source} })`) as (
      client: typeof GoogleGenAI
    ) => Promise<void>;
    await run(GoogleGenAI);
    expect(construct).toHaveBeenCalledWith({ apiKey: secret, httpOptions: { baseUrl: `${endpoint}/gemini` } });
    expect(generateContent).toHaveBeenCalledWith({ model: route, contents: 'Hello' });
  });

  it('configures and calls OpenAI TypeScript, LangChain, and Vercel AI SDK clients', async () => {
    const openAiConstruct = vi.fn();
    const chatCreate = vi.fn().mockResolvedValue({});
    class OpenAI {
      chat = { completions: { create: chatCreate } };

      constructor(options: { apiKey: string; baseURL: string }) {
        openAiConstruct(options);
      }
    }
    const openAiTs = sdkSnippet(
      { sdk: 'openai', method: 'chat.completions' },
      secret,
      endpoint,
      route,
      'openai-ts'
    ).replace(/^import[^\n]+\n/, '');
    const runOpenAi = runInNewContext(`(async (OpenAI) => { ${openAiTs} })`) as (
      client: typeof OpenAI
    ) => Promise<void>;
    await runOpenAi(OpenAI);
    expect(openAiConstruct).toHaveBeenCalledWith({ apiKey: secret, baseURL: `${endpoint}/v1` });
    expect(chatCreate).toHaveBeenCalledWith({ model: route, messages: [{ role: 'user', content: 'Hello' }] });

    const langChainConstruct = vi.fn();
    const invoke = vi.fn().mockResolvedValue({});
    class ChatOpenAI {
      invoke = invoke;

      constructor(options: Record<string, unknown>) {
        langChainConstruct(options);
      }
    }
    const langChainSource = sdkSnippet(
      { sdk: 'openai', method: 'responses' },
      secret,
      endpoint,
      route,
      'langchain'
    ).replace(/^import[^\n]+\n/, '');
    const runLangChain = runInNewContext(`(async (ChatOpenAI) => { ${langChainSource} })`) as (
      client: typeof ChatOpenAI
    ) => Promise<void>;
    await runLangChain(ChatOpenAI);
    expect(langChainConstruct).toHaveBeenCalledWith({
      model: route,
      apiKey: secret,
      useResponsesApi: true,
      configuration: { baseURL: `${endpoint}/v1` }
    });
    expect(invoke).toHaveBeenCalledWith('Hello');

    const createOpenAI = vi.fn(() => ({
      chat: (model: string) => ({ kind: 'chat', model }),
      responses: (model: string) => ({ kind: 'responses', model })
    }));
    const generateText = vi.fn().mockResolvedValue({ text: 'ok' });
    const vercelSource = sdkSnippet(
      { sdk: 'openai', method: 'chat.completions' },
      secret,
      endpoint,
      route,
      'vercel-ai'
    ).replace(/^(?:import[^\n]+\n)+/, '');
    const runVercel = runInNewContext(`(async (createOpenAI, generateText) => { ${vercelSource} })`) as (
      a: typeof createOpenAI,
      b: typeof generateText
    ) => Promise<void>;
    await runVercel(createOpenAI, generateText);
    expect(createOpenAI).toHaveBeenCalledWith({ apiKey: secret, baseURL: `${endpoint}/v1` });
    expect(generateText).toHaveBeenCalledWith({ model: { kind: 'chat', model: route }, prompt: 'Hello' });
  });

  it('generates OpenAI Python and Anthropic Python snippets with proper escaping and placeholder keys', () => {
    const openAiPy = sdkSnippet(
      { sdk: 'openai', method: 'responses' },
      undefined,
      `${endpoint}/`,
      route,
      'openai-python'
    );
    expect(openAiPy).toContain(`api_key=${JSON.stringify(DEFAULT_API_KEY_PLACEHOLDER)}`);
    expect(openAiPy).toContain(`base_url=${JSON.stringify(`${endpoint}/v1`)}`);
    expect(openAiPy).toContain(`client.responses.create(`);
    expect(openAiPy).toContain(`model=${JSON.stringify(route)}`);
    expect(openAiPy).toContain(`input="Hello"`);

    const anthropicPy = sdkSnippet({ sdk: 'anthropic', method: 'messages' }, '', endpoint, route, 'anthropic-python');
    expect(anthropicPy).toContain('from anthropic import Anthropic');
    expect(anthropicPy).toContain(`api_key=${JSON.stringify(DEFAULT_API_KEY_PLACEHOLDER)}`);
    expect(anthropicPy).toContain(`base_url=${JSON.stringify(`${endpoint}/anthropic`)}`);
    expect(anthropicPy).toContain(`model=${JSON.stringify(route)}`);
  });

  it('escapes shell metacharacters in cURL for literal secrets and expands $OLP_API_KEY for placeholders', () => {
    const trickySecret = "sk-'$HOME'`id`";
    const literalCurl = sdkSnippet(
      { sdk: 'openai', method: 'chat.completions' },
      trickySecret,
      endpoint,
      "route's-1",
      'curl'
    );
    expect(literalCurl).toContain(`curl '${endpoint}/v1/chat/completions'`);
    expect(literalCurl).toContain(`-H 'Authorization: Bearer sk-'\\''$HOME'\\''\`id\`'`);
    expect(literalCurl).toContain(`-d '{"model":"route'\\''s-1","messages":[{"role":"user","content":"Hello"}]}'`);

    const placeholderCurl = sdkSnippet(
      { sdk: 'openai', method: 'chat.completions' },
      undefined,
      endpoint,
      'chat-prod',
      'curl'
    );
    expect(placeholderCurl).toContain(`-H "Authorization: Bearer $OLP_API_KEY"`);

    const anthropicCurl = sdkSnippet(
      { sdk: 'anthropic', method: 'messages' },
      undefined,
      endpoint,
      'claude-prod',
      'curl'
    );
    expect(anthropicCurl).toContain(`curl '${endpoint}/anthropic/v1/messages'`);
    expect(anthropicCurl).toContain(`-H "x-api-key: $OLP_API_KEY"`);
    expect(anthropicCurl).toContain(`-H 'anthropic-version: 2023-06-01'`);

    const geminiCurl = sdkSnippet(
      { sdk: 'gemini', method: 'generateContent' },
      undefined,
      endpoint,
      'gemini prod',
      'curl'
    );
    expect(geminiCurl).toContain(`curl '${endpoint}/gemini/v1beta/models/gemini%20prod:generateContent'`);
    expect(geminiCurl).toContain(`-H "x-goog-api-key: $OLP_API_KEY"`);
  });

  it('maps embeddings-only routes strictly to cURL, OpenAI Python, and OpenAI TypeScript', () => {
    const embeddingsExample = { sdk: 'openai', method: 'embeddings' } as const;
    expect(targetsForExample(embeddingsExample)).toEqual(['curl', 'openai-python', 'openai-ts']);

    const curl = sdkSnippet(embeddingsExample, undefined, endpoint, 'embed-route', 'curl');
    expect(curl).toContain(`${endpoint}/v1/embeddings`);
    expect(curl).toContain(`"input":"Hello"`);

    const py = sdkSnippet(embeddingsExample, undefined, endpoint, 'embed-route', 'openai-python');
    expect(py).toContain('client.embeddings.create(');
    expect(py).toContain('input="Hello"');

    const ts = sdkSnippet(embeddingsExample, undefined, endpoint, 'embed-route', 'openai-ts');
    expect(ts).toContain('client.embeddings.create({');
    expect(ts).toContain('input: "Hello"');
  });

  it('collects all 8 targets in canonical order and resolves gateway base URLs', () => {
    const options = targetsForExamples([
      { sdk: 'openai', method: 'chat.completions' },
      { sdk: 'anthropic', method: 'messages' },
      { sdk: 'gemini', method: 'generateContent' }
    ]);
    expect(options.map((option) => option.target)).toEqual([
      'curl',
      'openai-python',
      'openai-ts',
      'anthropic-ts',
      'anthropic-python',
      'gemini-ts',
      'langchain',
      'vercel-ai'
    ]);
    expect(gatewayBaseUrl({ sdk: 'openai', method: 'chat.completions' }, `${endpoint}/`)).toBe(`${endpoint}/v1`);
    expect(gatewayBaseUrl({ sdk: 'anthropic', method: 'messages' }, endpoint)).toBe(`${endpoint}/anthropic`);
    expect(gatewayBaseUrl({ sdk: 'gemini', method: 'generateContent' }, endpoint)).toBe(`${endpoint}/gemini`);
  });
});
