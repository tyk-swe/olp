import { describe, expect, it } from 'vitest';
import { generateCodeSnippet, type CodeExportInput } from './codeExport';

const sampleInput: CodeExportInput = {
  model: 'support-chat',
  surface: 'openai',
  system: 'You are a concise support engineer.',
  messages: [
    { role: 'user', content: 'Why HTTP 429?' },
    { role: 'assistant', content: 'Check Retry-After.' },
    { role: 'user', content: 'Show a curl command.' }
  ],
  temperature: 0.2,
  topP: 0.9,
  maxOutputTokens: 1024,
  stream: true,
  baseUrl: 'https://proxy.example.com'
};

describe('generateCodeSnippet', () => {
  it('generates OpenAI curl, Python, and TypeScript snippets with system, messages, and parameters', () => {
    const curl = generateCodeSnippet('curl', sampleInput);
    expect(curl).toContain('https://proxy.example.com/v1/chat/completions');
    expect(curl).toContain('"model": "support-chat"');
    expect(curl).toContain('"role": "system"');
    expect(curl).toContain('"top_p": 0.9');
    expect(curl).toContain('"stream": true');

    const py = generateCodeSnippet('python', sampleInput);
    expect(py).toContain('from openai import OpenAI');
    expect(py).toContain('base_url="https://proxy.example.com/v1"');
    expect(py).toContain('model="support-chat"');
    expect(py).toContain('top_p=0.9');
    expect(py).toContain('stream=True');

    const ts = generateCodeSnippet('typescript', sampleInput);
    expect(ts).toContain("import OpenAI from 'openai'");
    expect(ts).toContain('"model": "support-chat"');
    expect(ts).toContain('"max_completion_tokens": 1024');
  });

  // The gateway serves these clients under a surface prefix
  // (internal/gateway/surface/{anthropic,gemini}/surface.go).
  it('points Anthropic snippets and SDK base URLs at the /anthropic surface', () => {
    const anthropicInput: CodeExportInput = { ...sampleInput, surface: 'anthropic', stream: false };
    expect(generateCodeSnippet('curl', anthropicInput)).toContain('https://proxy.example.com/anthropic/v1/messages');
    expect(generateCodeSnippet('curl', anthropicInput)).toContain('"system": "You are a concise support engineer."');
    expect(generateCodeSnippet('python', anthropicInput)).toContain('base_url="https://proxy.example.com/anthropic"');
    expect(generateCodeSnippet('typescript', anthropicInput)).toContain(
      'baseURL: "https://proxy.example.com/anthropic"'
    );
    expect(generateCodeSnippet('curl', { ...anthropicInput, composer: 'advanced' })).toContain(
      'https://proxy.example.com/anthropic/v1/messages'
    );
  });

  it('points Gemini snippets at the /gemini surface', () => {
    const geminiInput: CodeExportInput = { ...sampleInput, surface: 'gemini', stream: true };
    const url = 'https://proxy.example.com/gemini/v1beta/models/support-chat:streamGenerateContent?alt=sse';
    const curl = generateCodeSnippet('curl', geminiInput);
    expect(curl).toContain(url);
    expect(curl).toContain('"systemInstruction"');
    expect(curl).toContain('"role": "model"');
    expect(generateCodeSnippet('python', geminiInput)).toContain(url);
    expect(generateCodeSnippet('typescript', geminiInput)).toContain(url);
    expect(generateCodeSnippet('curl', { ...geminiInput, composer: 'advanced' })).toContain(url);
    expect(generateCodeSnippet('curl', { ...geminiInput, composer: 'advanced', operation: 'token_count' })).toContain(
      'https://proxy.example.com/gemini/v1beta/models/support-chat:countTokens'
    );
  });

  it('serializes parsed tool definitions for OpenAI, Anthropic, and Gemini across curl, Python, and TypeScript', () => {
    const tools = [
      {
        name: 'get_weather',
        description: 'Get weather for a city',
        input_schema: { type: 'object', properties: { city: { type: 'string' } }, required: ['city'] }
      }
    ];

    const openaiInput: CodeExportInput = { ...sampleInput, surface: 'openai', stream: false, tools };
    expect(generateCodeSnippet('curl', openaiInput)).toContain('"type": "function"');
    expect(generateCodeSnippet('curl', openaiInput)).toContain('"name": "get_weather"');
    expect(generateCodeSnippet('python', openaiInput)).toContain('tools=[');
    expect(generateCodeSnippet('python', openaiInput)).toContain('"parameters":');
    expect(generateCodeSnippet('typescript', openaiInput)).toContain('"type": "function"');

    const anthropicInput: CodeExportInput = { ...sampleInput, surface: 'anthropic', stream: false, tools };
    expect(generateCodeSnippet('curl', anthropicInput)).toContain('"input_schema"');
    expect(generateCodeSnippet('python', anthropicInput)).toContain('tools=[');
    expect(generateCodeSnippet('python', anthropicInput)).toContain('"input_schema":');
    expect(generateCodeSnippet('typescript', anthropicInput)).toContain('"input_schema"');

    const geminiInput: CodeExportInput = { ...sampleInput, surface: 'gemini', stream: false, tools };
    expect(generateCodeSnippet('curl', geminiInput)).toContain('"functionDeclarations"');
    expect(generateCodeSnippet('python', geminiInput)).toContain('"functionDeclarations":');
    expect(generateCodeSnippet('typescript', geminiInput)).toContain('"functionDeclarations"');
  });

  it('serializes responseSchema for OpenAI, Anthropic, and Gemini with valid Python booleans', () => {
    const responseSchema = {
      type: 'json_schema' as const,
      name: 'playground_response',
      strict: true as const,
      schema: {
        type: 'object',
        properties: { answer: { type: 'string' } },
        required: ['answer'],
        additionalProperties: false
      }
    };

    const openaiInput: CodeExportInput = { ...sampleInput, surface: 'openai', stream: false, responseSchema };
    expect(generateCodeSnippet('curl', openaiInput)).toContain('"response_format"');
    expect(generateCodeSnippet('curl', openaiInput)).toContain('"name": "playground_response"');
    const openaiPy = generateCodeSnippet('python', openaiInput);
    expect(openaiPy).toContain('response_format={');
    expect(openaiPy).toContain('"strict": True');
    expect(openaiPy).toContain('"additionalProperties": False');
    expect(generateCodeSnippet('typescript', openaiInput)).toContain('"response_format"');

    const anthropicInput: CodeExportInput = { ...sampleInput, surface: 'anthropic', stream: false, responseSchema };
    expect(generateCodeSnippet('curl', anthropicInput)).toContain('"output_config"');
    expect(generateCodeSnippet('python', anthropicInput)).toContain('output_config={');
    expect(generateCodeSnippet('typescript', anthropicInput)).toContain('"output_config"');

    const geminiInput: CodeExportInput = { ...sampleInput, surface: 'gemini', stream: false, responseSchema };
    expect(generateCodeSnippet('curl', geminiInput)).toContain('"responseMimeType": "application/json"');
    expect(generateCodeSnippet('curl', geminiInput)).toContain('"responseJsonSchema"');
    const geminiPy = generateCodeSnippet('python', geminiInput);
    expect(geminiPy).toContain('"responseJsonSchema":');
    expect(geminiPy).toContain('"additionalProperties": False');
    expect(generateCodeSnippet('typescript', geminiInput)).toContain('"responseJsonSchema"');
  });

  it('emits X-OLP-Routing header only when routing overrides are non-empty', () => {
    const defaultRouting = {
      ignore: [],
      only: null,
      order: null,
      quantizations: null,
      regions: null,
      allow_fallbacks: null,
      deny_data_collection: false,
      require_parameters: false,
      require_zero_data_retention: false,
      preferred_max_latency_ms: null,
      preferred_min_throughput: null,
      max_cost: null,
      max_price: null,
      strategy: null
    };
    expect(generateCodeSnippet('curl', { ...sampleInput, routing: defaultRouting })).not.toContain('X-OLP-Routing');
    expect(generateCodeSnippet('python', { ...sampleInput, routing: defaultRouting })).not.toContain('X-OLP-Routing');
    expect(generateCodeSnippet('typescript', { ...sampleInput, routing: defaultRouting })).not.toContain(
      'X-OLP-Routing'
    );

    const activeRouting = { ...defaultRouting, strategy: 'price', allow_fallbacks: false, max_attempts: 2 };
    for (const surface of ['openai', 'anthropic', 'gemini'] as const) {
      const input: CodeExportInput = { ...sampleInput, surface, routing: activeRouting };
      const curl = generateCodeSnippet('curl', input);
      const py = generateCodeSnippet('python', input);
      const ts = generateCodeSnippet('typescript', input);
      expect(curl).toContain('X-OLP-Routing:');
      expect(curl).toContain('"strategy":"price"');
      expect(curl).toContain('"allow_fallbacks":false');
      expect(py).toContain('X-OLP-Routing');
      expect(ts).toContain('X-OLP-Routing');
    }
  });

  it('exports advanced and native operations with matching paths, headers, and payloads', () => {
    const embeddingsCurl = generateCodeSnippet('curl', {
      model: 'embed-route',
      surface: 'openai',
      messages: [],
      stream: false,
      baseUrl: 'https://proxy.example.com',
      composer: 'advanced',
      operation: 'embeddings',
      rawJson: JSON.stringify({ model: '', input: ['hello'] })
    });
    expect(embeddingsCurl).toContain('https://proxy.example.com/v1/embeddings');
    expect(embeddingsCurl).toContain('"model": "embed-route"');
    expect(embeddingsCurl).not.toContain('/v1/chat/completions');

    const voyageCurl = generateCodeSnippet('curl', {
      model: 'embed-route',
      surface: 'openai',
      messages: [],
      stream: false,
      baseUrl: 'https://proxy.example.com',
      composer: 'advanced',
      operation: 'embeddings',
      nativeDialect: 'voyage-embeddings',
      rawJson: JSON.stringify({ model: '', input: ['hello'], output_dtype: 'ubinary' })
    });
    expect(voyageCurl).toContain('https://proxy.example.com/native/voyage-embeddings/models/embed-route');
    expect(voyageCurl).toContain('X-OLP-Client-Contract: raw-vector-storage/1');

    const rerankTs = generateCodeSnippet('typescript', {
      model: 'rerank-route',
      surface: 'openai',
      messages: [],
      stream: false,
      baseUrl: 'https://proxy.example.com',
      composer: 'advanced',
      operation: 'rerank',
      rawJson: JSON.stringify({ model: '', query: 'gateway', documents: ['a', 'b'] })
    });
    expect(rerankTs).toContain('https://proxy.example.com/v1/rerank');
    expect(rerankTs).toContain('"query": "gateway"');

    const moderationPy = generateCodeSnippet('python', {
      model: 'mod-route',
      surface: 'openai',
      messages: [],
      stream: false,
      baseUrl: 'https://proxy.example.com',
      composer: 'advanced',
      operation: 'moderation',
      rawJson: JSON.stringify({ model: '', input: 'check this' })
    });
    expect(moderationPy).toContain('https://proxy.example.com/v1/moderations');
    expect(moderationPy).toContain('httpx.post');

    const ocrCurl = generateCodeSnippet('curl', {
      model: 'ocr-route',
      surface: 'openai',
      messages: [],
      stream: false,
      baseUrl: 'https://proxy.example.com',
      composer: 'advanced',
      operation: 'ocr',
      nativeDialect: 'mistral-ocr',
      rawJson: JSON.stringify({ model: '', document: { type: 'image_url', image_url: 'data:image/png;base64,abc' } })
    });
    expect(ocrCurl).toContain('https://proxy.example.com/v1/ocr');
    expect(ocrCurl).toContain('"model": "ocr-route"');

    const searchCurl = generateCodeSnippet('curl', {
      model: 'search-route',
      surface: 'openai',
      messages: [],
      stream: false,
      baseUrl: 'https://proxy.example.com',
      composer: 'advanced',
      operation: 'search',
      nativeDialect: 'perplexity-search',
      rawJson: JSON.stringify({ query: 'API gateway', max_results: 3 })
    });
    expect(searchCurl).toContain('https://proxy.example.com/v1/search');
    expect(searchCurl).toContain('X-OLP-Route: search-route');
    expect(searchCurl).not.toContain('"model"');

    const audioInput: CodeExportInput = {
      model: 'whisper-route',
      surface: 'openai',
      messages: [],
      stream: false,
      baseUrl: 'https://proxy.example.com',
      composer: 'advanced',
      operation: 'translation',
      routing: { strategy: 'latency' },
      audio: { fileName: 'clip.wav', prompt: 'Translate cleanly', temperature: '0.2', format: 'verbose_json' }
    };
    const audioCurl = generateCodeSnippet('curl', audioInput);
    expect(audioCurl).toContain('https://proxy.example.com/v1/audio/translations');
    expect(audioCurl).toContain('model=whisper-route');
    expect(audioCurl).toContain('file=@clip.wav');
    expect(audioCurl).toContain('prompt=Translate cleanly');
    expect(audioCurl).toContain('temperature=0.2');
    expect(audioCurl).toContain('response_format=verbose_json');
    expect(audioCurl).toContain('X-OLP-Routing:');

    const audioPy = generateCodeSnippet('python', audioInput);
    expect(audioPy).toContain('/v1/audio/translations');
    expect(audioPy).toContain('files={"file": ("clip.wav", audio_file)}');
    expect(audioPy).toContain('"response_format": "verbose_json"');

    const audioTs = generateCodeSnippet('typescript', audioInput);
    expect(audioTs).toContain('/v1/audio/translations');
    expect(audioTs).toContain('new FormData()');
    expect(audioTs).toContain('form.set(\'response_format\', "verbose_json")');
  });

  it('exports published olp_prompt references without messages across curl, Python, and TypeScript', () => {
    const base: CodeExportInput = {
      model: 'support-chat',
      surface: 'openai',
      system: 'System {{tone}}',
      messages: [{ role: 'user', content: 'Help {{customer}}' }],
      temperature: 0.2,
      stream: false,
      baseUrl: 'https://proxy.example.com',
      promptReference: { id: 'pub-prompt-1', label: 'production', variables: { customer: 'Acme', tone: 'concise' } }
    };

    const openaiCurl = generateCodeSnippet('curl', base);
    expect(openaiCurl).toContain('https://proxy.example.com/v1/chat/completions');
    expect(openaiCurl).toContain('"olp_prompt"');
    expect(openaiCurl).toContain('"id": "pub-prompt-1"');
    expect(openaiCurl).toContain('"label": "production"');
    expect(openaiCurl).toContain('"customer": "Acme"');
    expect(openaiCurl).not.toContain('"messages"');

    const anthropicPy = generateCodeSnippet('python', {
      ...base,
      surface: 'anthropic',
      promptReference: { id: 'pub-prompt-1', revisionId: 'rev-999', variables: { customer: 'Acme' } }
    });
    expect(anthropicPy).toContain('https://proxy.example.com/anthropic/v1/messages');
    expect(anthropicPy).toContain('"olp_prompt"');
    expect(anthropicPy).toContain('"revision_id": "rev-999"');
    expect(anthropicPy).not.toContain('"messages"');
    expect(anthropicPy).not.toContain('"system"');

    const geminiTs = generateCodeSnippet('typescript', {
      ...base,
      surface: 'gemini',
      promptReference: { id: 'pub-prompt-1', label: 'staging' }
    });
    expect(geminiTs).toContain('https://proxy.example.com/gemini/v1beta/models/support-chat:generateContent');
    expect(geminiTs).toContain('"olp_prompt"');
    expect(geminiTs).toContain('"label": "staging"');
    expect(geminiTs).not.toContain('"contents"');
    expect(geminiTs).not.toContain('"systemInstruction"');
    expect(geminiTs).not.toContain('"variables"');
  });

  it('exports provider-specific multimodal image blocks with base64 placeholders across OpenAI, Anthropic, and Gemini', () => {
    const inlinePng =
      'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=';
    const visionInput: CodeExportInput = {
      model: 'vision-route',
      surface: 'openai',
      messages: [
        {
          role: 'user',
          content: 'Compare these two images.',
          attachments: [
            { url: inlinePng, mime_type: 'image/png', filename: 'local.png' },
            { url: 'https://example.com/remote.webp', filename: 'remote.webp' }
          ]
        }
      ],
      stream: false,
      baseUrl: 'https://proxy.example.com'
    };

    const openaiCurl = generateCodeSnippet('curl', visionInput);
    expect(openaiCurl).toContain('"type": "image_url"');
    expect(openaiCurl).toContain('data:image/png;base64,<BASE64_IMAGE_DATA>');
    expect(openaiCurl).toContain('https://example.com/remote.webp');
    expect(openaiCurl).not.toContain('iVBORw0KGgo');

    const openaiPy = generateCodeSnippet('python', visionInput);
    expect(openaiPy).toContain('"type": "image_url"');
    expect(openaiPy).toContain('<BASE64_IMAGE_DATA>');

    const openaiTs = generateCodeSnippet('typescript', visionInput);
    expect(openaiTs).toContain('"type": "image_url"');
    expect(openaiTs).toContain('https://example.com/remote.webp');

    const anthropicInput: CodeExportInput = { ...visionInput, surface: 'anthropic' };
    const anthropicCurl = generateCodeSnippet('curl', anthropicInput);
    expect(anthropicCurl).toContain('"type": "image"');
    expect(anthropicCurl).toContain('"type": "base64"');
    expect(anthropicCurl).toContain('"media_type": "image/png"');
    expect(anthropicCurl).toContain('"data": "<BASE64_IMAGE_DATA>"');
    expect(anthropicCurl).toContain('"type": "url"');
    expect(anthropicCurl).toContain('"url": "https://example.com/remote.webp"');
    expect(anthropicCurl).not.toContain('iVBORw0KGgo');

    const geminiInput: CodeExportInput = { ...visionInput, surface: 'gemini' };
    const geminiCurl = generateCodeSnippet('curl', geminiInput);
    expect(geminiCurl).toContain('"inlineData"');
    expect(geminiCurl).toContain('"mimeType": "image/png"');
    expect(geminiCurl).toContain('"data": "<BASE64_IMAGE_DATA>"');
    expect(geminiCurl).toContain('"fileData"');
    expect(geminiCurl).toContain('"mimeType": "image/webp"');
    expect(geminiCurl).toContain('"fileUri": "https://example.com/remote.webp"');
    expect(geminiCurl).not.toContain('iVBORw0KGgo');
  });
});
