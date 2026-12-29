# Client compatibility

For ordinary inference, give the client the base URL of its surface (`/v1` for OpenAI, `/anthropic` for Anthropic, `/gemini` for Gemini or `/bedrock` for AWS Bedrock SDK ingress), an OLP API key with `inference` scope and the published route slug as the model name. Use a `transformed` route when translating between dialects, or a `strict` route to preserve native invocation.

Generate mounted-key shell, JavaScript, Python, or Go setup with [`olp client-env`](../operate/automation.md#configure-qualified-clients). For subscription-backed coding routes (`/code/{slug}`), see [Code mode](code-mode.md#client-configuration).

Compatibility outside the [code-mode fixture lanes](../develop/qualification.md#code-mode-qualification) (whose lockfile pins live in [`tests/qualification/clients/package.json`](../../tests/qualification/clients/package.json)) is not continuously tested in CI. Verify a client release by running it against your gateway before relying on it.

## Supported clients and surfaces

| Client | Surface prefix | `olp client-env` name | Key notes |
| --- | --- | --- | --- |
| Claude Code | `/anthropic` | `claude-code` | Point Haiku/small-fast background models at a published route; `Anthropic-Beta` forwards on strict/declared profiles |
| Codex CLI | `/v1` (Responses) | `codex` | Disable `web_search` and `multi_agent` on strict routes |
| Gemini CLI | `/gemini` | `gemini-cli` | Select `gemini-api-key` auth in `~/.gemini/settings.json`; define a custom model alias for transformed Chat targets |
| OpenAI Agents SDK | `/v1` | `openai-agents` | Use Responses and choose a target that supports your tool guarantees |
| Vercel AI SDK | `/v1`, `/anthropic/v1`, `/gemini/v1beta` | `vercel` | Anthropic and Google providers expect versioned base URLs; use `olp.chat()` for Chat Completions |
| LangChain | `/v1`, `/anthropic`, `/gemini` | `langchain` | Set `maxRetries` explicitly and choose a route name the installed client recognizes for multimodal inputs |
| LlamaIndex.TS | `/v1`, `/anthropic`, `/gemini` | `llamaindex` | For existing integrations. Use `AnthropicSession` for Anthropic and check model support in the installed package |
| Official Go SDKs | `/v1`, `/anthropic`, `/gemini` | `openai`, `anthropic`, `gemini` (`--format go`) | OpenAI Go requires HTTPS (or `option.WithUnsafeAllowHTTP()` on loopback) |
| AWS Bedrock SDK | `/bedrock` | (none) | Send `X-OLP-API-Key` or non-SigV4 Bearer; pass route slug as `ModelId` |

## Client configurations

Most examples use the `assistant` route for generation. Replace the sample
origin and route names with yours, and load the [gateway key](../getting-started.md#create-an-api-key)
as `OLP_API_KEY`. Embedding calls need a route supporting `embeddings`.
A model name recognized by a framework must also be a published route slug.

For ordinary generation, send the gateway key as a bearer token in
`Authorization`. OLP also accepts `Api-Key` on the OpenAI surface and
`X-Api-Key` on Anthropic. On `/v1/`, `X-Api-Key` is a fallback when both
`Authorization` and `Api-Key` are empty. Gemini checks for a bearer token,
then `X-Goog-Api-Key`, then the `key` query parameter. Prefer a header to
keep the key out of URLs.

If one client succeeds and another sees `capability_not_certified` for the same
slug, check the model's [declared or certified surfaces and modes](../getting-started.md#connect-another-client).
A streaming Messages call and a unary Responses call require different
capabilities even when both translate to the same upstream.

To diagnose a client failure, [preview the published route](../operate/automation.md#published-route-lifecycle)
using the same surface, dialect and streaming mode. Compare the published
release with the one installed on the serving gateway. Then use a request
with the application's own key to verify route access and live eligibility.

### Official SDKs

Use Responses for new OpenAI integrations. A strict Chat Completions route
uses `client.chat.completions.create` instead. Each example below uses a
route named `assistant` and reads its key from `OLP_API_KEY`. Choose the
call for your surface. A route needs a matching capability for each
surface and mode you use.

On December 17, 2026, all nine clients below completed unary and streaming
requests against the local fixture provider. The Python checks also covered
parallel tool calls, replay and structured output on Responses and Messages,
plus creation, retrieval, streaming, cancellation and deletion on Gemini
Interactions.

| Language | OpenAI | Anthropic | Gemini |
| --- | --- | --- | --- |
| Python | `openai` 3.72.0 | `anthropic` 2.22.0 | `google-genai` 3.11.1 |
| JavaScript | `openai` 7.77.0 | `@anthropic-ai/sdk` 1.22.0 | `@google/genai` 3.11.1 |
| Go | `openai-go/v4` 4.12.0 | `anthropic-sdk-go` 1.84.0 | `google.golang.org/genai` 1.84.0 |

#### Python

Install the packages for the clients you use and keep the matching imports
and calls.

```python
import os
from openai import OpenAI
from anthropic import Anthropic
from google import genai

key = os.environ["OLP_API_KEY"]
origin = "https://olp.example.com"
model = "assistant"

client = OpenAI(api_key=key, base_url=origin + "/v1")
print(client.responses.create(model=model, input="Hello").output_text)

claude = Anthropic(api_key=key, base_url=origin + "/anthropic")
message = claude.messages.create(
    model=model, max_tokens=128, messages=[{"role": "user", "content": "Hello"}]
)
print(message.content[0].text)

gemini = genai.Client(api_key=key, http_options={"base_url": origin + "/gemini"})
print(gemini.models.generate_content(model=model, contents="Hello").text)
```

#### JavaScript

```javascript
import OpenAI from 'openai';
import Anthropic from '@anthropic-ai/sdk';
import { GoogleGenAI } from '@google/genai';

const apiKey = process.env.OLP_API_KEY;
const origin = 'https://olp.example.com';
const model = 'assistant';

const client = new OpenAI({ apiKey, baseURL: origin + '/v1' });
console.log((await client.responses.create({ model, input: 'Hello' })).output_text);

const claude = new Anthropic({ apiKey, baseURL: origin + '/anthropic' });
const message = await claude.messages.create({
  model, max_tokens: 128, messages: [{ role: 'user', content: 'Hello' }]
});
console.log(message.content[0].text);

const gemini = new GoogleGenAI({ apiKey, httpOptions: { baseUrl: origin + '/gemini' } });
console.log((await gemini.models.generateContent({ model, contents: 'Hello' })).text);
```

#### Go

This example uses OpenAI Go v4. Run `go mod tidy` in a Go module to install
the imported packages.

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/anthropics/anthropic-sdk-go"
	anthropicoption "github.com/anthropics/anthropic-sdk-go/option"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/responses"
	"google.golang.org/genai"
)

func main() {
	ctx := context.Background()
	key := os.Getenv("OLP_API_KEY")
	const origin = "https://olp.example.com"
	const model = "assistant"

	client := openai.NewClient(option.WithAPIKey(key), option.WithBaseURL(origin+"/v1"))
	reply, err := client.Responses.New(ctx, responses.ResponseNewParams{
		Model: model,
		Input: responses.ResponseNewParamsInputUnion{OfString: openai.String("Hello")},
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(reply.OutputText())

	claude := anthropic.NewClient(anthropicoption.WithAPIKey(key), anthropicoption.WithBaseURL(origin+"/anthropic"))
	message, err := claude.Messages.New(ctx, anthropic.MessageNewParams{
		Model: model, MaxTokens: 128,
		Messages: []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock("Hello"))},
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(message.Content[0].Text)

	gemini, err := genai.NewClient(ctx, &genai.ClientConfig{
		APIKey: key, Backend: genai.BackendGeminiAPI,
		HTTPOptions: genai.HTTPOptions{BaseURL: origin + "/gemini"},
	})
	if err != nil {
		log.Fatal(err)
	}
	result, err := gemini.Models.GenerateContent(ctx, model, genai.Text("Hello"), nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(result.Text())
}
```

#### Streaming and follow-up turns

On a streaming route, the Python Responses helper delivers text as it arrives.

```python
with client.responses.stream(model=model, input="Hello") as stream:
    for event in stream:
        if event.type == "response.output_text.delta":
            print(event.delta, end="", flush=True)
    reply = stream.get_final_response()
```

For a stateless follow-up, include the original input and all of `reply.output`
in the next `input` array. For each function call, append a
`function_call_output` with the matching `call_id` and your result in `output`.
For Messages, keep the assistant's full `content` and put each `tool_result`
in the next user message with the matching `tool_use_id`. Keep reasoning
blocks and signatures intact. See [reasoning across turns](compatibility.md#reasoning-across-turns).

### Claude Code

OLP forwards `Anthropic-Beta` and its paired request fields unchanged on strict `anthropic-messages` routes and on transformed routes whose profile declares `Anthropic-Beta` (`anthropic-messages`, `vertex-anthropic`). Point background model variables at a published route so Haiku/small-fast calls stay on the gateway:

```sh
export ANTHROPIC_BASE_URL=https://olp.example.com/anthropic
export ANTHROPIC_API_KEY="$OLP_API_KEY"
export ANTHROPIC_DEFAULT_HAIKU_MODEL=assistant ANTHROPIC_SMALL_FAST_MODEL=assistant
export CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1
claude -p "Hello" --model assistant
```

For scripted checks, pass `--output-format json --permission-mode default`. For a Chat Completions target, publish a transformed route certified for streaming Anthropic generation (pass `MAX_THINKING_TOKENS=0` if disabling thinking).

### Codex CLI

Configure OLP as a custom Responses provider in `$CODEX_HOME/config.toml` (`~/.codex/config.toml`). Disable Codex's provider-hosted tools on strict routes (`state_carrier` refusal otherwise):

```toml
model = "assistant"
model_provider = "olp"
web_search = "disabled"          # strict route only
check_for_update_on_startup = false

[features]
multi_agent = false              # strict route only

[model_providers.olp]
name = "OLP"
base_url = "https://olp.example.com/v1"
env_key = "OLP_API_KEY"
wire_api = "responses"
```

```sh
codex exec "Hello"
```

### Gemini CLI

Merge `gemini-api-key` auth into `~/.gemini/settings.json` (required in headless mode) and trust the workspace with `--skip-trust` or `GEMINI_CLI_TRUST_WORKSPACE=true`. When targeting a transformed Chat Completions route (Gemini CLI 0.72.0 sends unsupported `topK` by default), also add a custom model alias with an empty config:

```json
{
  "security": { "auth": { "selectedType": "gemini-api-key" } },
  "modelConfigs": {
    "customAliases": { "assistant": { "modelConfig": { "model": "assistant" } } }
  }
}
```

```sh
export GOOGLE_GEMINI_BASE_URL=https://olp.example.com/gemini
export GEMINI_API_KEY="$OLP_API_KEY"
gemini --skip-trust --model assistant -p "Hello"
```

The [recorded fixtures](../../tests/fixtures/clients/) cover headless greeting and tool-call turns against the local fixture vendor.

### OpenAI Agents SDK

```javascript
import { Agent, OpenAIProvider, Runner } from '@openai/agents';

const apiKey = process.env.OLP_API_KEY;
const runner = new Runner({
  modelProvider: new OpenAIProvider({ apiKey, baseURL: 'https://olp.example.com/v1', useResponses: true }),
  tracingDisabled: true
});
const agent = new Agent({ name: 'Assistant', model: 'assistant', modelSettings: { store: false } });
```

Set `useResponses: false` for Chat Completions. Keep `strict: true` when you require schema validation. See [tool compatibility](compatibility.md#what-translation-drops-or-refuses).

### Vercel AI SDK

```javascript
import { createAnthropic } from '@ai-sdk/anthropic';
import { createGoogleGenerativeAI } from '@ai-sdk/google';
import { createOpenAI } from '@ai-sdk/openai';
import { generateText } from 'ai';

const apiKey = process.env.OLP_API_KEY;
const olp = createOpenAI({ apiKey, baseURL: 'https://olp.example.com/v1' });
const claude = createAnthropic({ apiKey, baseURL: 'https://olp.example.com/anthropic/v1' });
const gemini = createGoogleGenerativeAI({ apiKey, baseURL: 'https://olp.example.com/gemini/v1beta' });
const { text } = await generateText({ model: olp('assistant'), prompt: 'Hello', maxRetries: 0 });
console.log(text);
```

Calling `olp('assistant')` selects Responses while `olp.chat('assistant')` selects Chat Completions. Anthropic structured output forces a tool call with parallel tool use disabled, which Gemini targets refuse.

### LangChain

The OLP generator uses `@langchain/google-genai` for Gemini.
[LangChain's integration guide](https://docs.langchain.com/oss/javascript/integrations/chat/google_generative_ai)
recommends `ChatGoogle` for new projects. If switching packages, verify the
base URL and authentication against your gateway before sending real traffic.

```javascript
import { ChatAnthropic } from '@langchain/anthropic';
import { ChatGoogleGenerativeAI, GoogleGenerativeAIEmbeddings } from '@langchain/google-genai';
import { ChatOpenAI, OpenAIEmbeddings } from '@langchain/openai';

const apiKey = process.env.OLP_API_KEY;
new ChatOpenAI({ model: 'assistant', apiKey, useResponsesApi: true, maxRetries: 0, configuration: { baseURL: 'https://olp.example.com/v1' } });
new ChatAnthropic({ model: 'assistant', apiKey, maxTokens: 1024, maxRetries: 0, anthropicApiUrl: 'https://olp.example.com/anthropic' });
new ChatGoogleGenerativeAI({ model: 'assistant', apiKey, maxRetries: 0, baseUrl: 'https://olp.example.com/gemini' });
new OpenAIEmbeddings({ model: 'embeddings', apiKey, maxRetries: 0, configuration: { baseURL: 'https://olp.example.com/v1' } });
new GoogleGenerativeAIEmbeddings({ model: 'gemini-embeddings', apiKey, baseUrl: 'https://olp.example.com/gemini' });
```

Pass `useResponsesApi: true` on `ChatOpenAI` for Responses. For multimodal inputs in `ChatGoogleGenerativeAI`, match the route slug to a Gemini model name recognized by your installed `@langchain/google-genai` version.

### LlamaIndex.TS

The [upstream TypeScript repository](https://github.com/run-llama/LlamaIndexTS)
is archived. OLP still generates constructor examples for existing
installations. Check the package versions in the application before using
the following imports.

```javascript
import { Anthropic, AnthropicSession } from '@llamaindex/anthropic';
import { Gemini, GeminiEmbedding } from '@llamaindex/google';
import { OpenAI, OpenAIEmbedding } from '@llamaindex/openai';

const apiKey = process.env.OLP_API_KEY;
new OpenAI({ model: 'assistant', apiKey, maxRetries: 0, baseURL: 'https://olp.example.com/v1' });
new Anthropic({ model: 'claude-sonnet-5-5', maxTokens: 1024, session: new AnthropicSession({ apiKey, maxRetries: 0, baseURL: 'https://olp.example.com/anthropic' }) });
new Gemini({ model: 'assistant', apiKey, maxRetries: 0, httpOptions: { baseUrl: 'https://olp.example.com/gemini' } });
new OpenAIEmbedding({ model: 'embeddings', apiKey, baseURL: 'https://olp.example.com/v1' });
new GeminiEmbedding({ model: 'gemini-embeddings', apiKey, httpOptions: { baseUrl: 'https://olp.example.com/gemini' } });
```

OpenAI framework embeddings use `/v1/embeddings` (including translated Gemini targets), whereas Google framework embeddings call native `embedContent`/`batchEmbedContents` (strict Gemini routes only).

### AWS Bedrock SDK

```go
client := bedrockruntime.New(bedrockruntime.Options{
	Region:       "us-east-1",
	BaseEndpoint: aws.String("https://olp.example.com/bedrock"),
	Credentials:  aws.AnonymousCredentials{},
	APIOptions: []func(*middleware.Stack) error{
		smithyhttp.AddHeaderValue("X-OLP-API-Key", olpKey),
	},
})
```

Incoming SigV4 is ignored and stripped before re-signing with the provider's AWS credentials; errors set `X-Amzn-Errortype`. See [Bedrock SDK ingress](providers.md#bedrock-sdk-ingress) and the [Bedrock surface error contract](compatibility.md#bedrock-surface).

## Client-facing gateway rules

- On ordinary generation routes, `model` is the published slug or a concrete name matched by a [wildcard route](routing.md#wildcard-routes). For example, send `team/assistant` to invoke a route published as `team/*`. Stateless callers can omit `store`. Use `store: false` to explicitly opt out of storage when your key permits it. Storing a response, continuing with `previous_response_id` or using a provider-owned resource requires a compatible target and [provider-state access](compatibility.md#provider-retained-state-and-batches). [Code mode](code-mode.md#client-configuration) takes the route in the URL and a published model or alias in the body.
- **Headers and cooldowns**: Every response carries `X-Request-Id` (plus matching `Request-Id` on Anthropic). Repeated `Anthropic-Beta` headers fold together; repeated `Anthropic-Version` headers refuse. An upstream `429` can return `429 upstream_rate_limit` to the client and cool the credential slot for `Retry-After` (default 10s). Later requests can receive `503` if no slot is eligible. See [response headers](../develop/gateway.md#response-headers) for retry and fallback details.
- **Translation rules**: See [Compatibility](compatibility.md#what-translation-drops-or-refuses) for strict tools, reasoning, `topK`, `max_tokens`, `safetySettings`, and media mappings, and [Providers](providers.md) for operation defaults.

## Stateless Chat reasoning

Send `X-OLP-Client-Contract: chat-reasoning-v1` on each translated Chat Completions call to receive private replay state in `choices[i].message.olp.reasoning_state`. For streaming, copy `choices[i].delta.olp.reasoning_state` to the corresponding assistant message before adding it to the history. Keep each choice separate. The value is opaque and can be absent when the upstream supplied no replayable state.

Return the assistant message, including its `olp` object and tool calls, in `messages` on the next request. Display only the readable `reasoning_content` and answer. Without the header, Chat clients continue to receive readable reasoning without an OLP replay field.

This contract works on transformed routes and in code mode. It does not require server-side conversation storage or a submission ID. See [reasoning across turns](compatibility.md#reasoning-across-turns) for eligibility and loss reporting.

## Negotiated tool continuation

`chat-anthropic-tools-v1` lets a strict OpenAI Chat route run multi-turn Anthropic extended-thinking tool loops while keeping Anthropic's encrypted reasoning state sealed in the gateway for up to 24 hours (native Anthropic SDK callers need no carrier).

Send `X-OLP-Continuation` and `X-OLP-Submission-ID` on each Chat Completions turn (requires key `inference`, route access, and `allow_provider_state: true`). Omit `X-OLP-Continuation-Handle` on the first turn. On each follow-up turn, keep the complete prior `messages` prefix and unchanged request controls, append the exact prior assistant message followed by either one ordered tool result per tool call or one user message (when the assistant made no tool calls), and send the previous `olp.handle` with a fresh `X-OLP-Submission-ID`:

```http
X-OLP-Continuation: chat-anthropic-tools-v1
X-OLP-Submission-ID: <unix-milliseconds>.<uuid>
X-OLP-Continuation-Handle: <olp.handle from the previous ready delivery (follow-up turns only)>
```

The submission ID must be within 15 minutes past and 5 minutes ahead of gateway time (`invalid_submission_identity`). Streaming chunks carry `olp.observation` extensions until a terminal `olp.ready: true` delivery provides `olp.handle` and `olp.native_usage`. Keep the same `X-OLP-Submission-ID` when retrying a failed request; recover a lost delivery via read-only `GET /v1/continuation-submissions/{timestamp.UUID}` or `GET /v1/continuations/{continuation_<uuid>}` with `X-OLP-Continuation: chat-anthropic-tools-v1`. Ambiguous accepted requests return `continuation_outcome_unknown` and must not be resent under a new submission ID. Bare SDK calls without the carrier fail pre-dispatch with `state_carrier`.

## Verifying a client by hand

Install the client outside the repository, point it at a local gateway using the configuration above, and run a unary call, a streaming call, a tool loop (where supported), and a refused request. Inspect both the client result and the upstream request, and record the client version, platform, route, and outcome with any change that depends on it.
