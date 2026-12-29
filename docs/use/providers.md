# Providers and connection profiles

A versioned provider profile selects the API dialect, hosting wrapper, authentication mode, and operation schemas for a provider connection. Every provider connection sets an explicit `profile_id` and `profile_revision` (currently `1` for built-in profiles, or the WebAssembly module digest for [plugin providers](plugins.md)). `GET /api/v1/provider-profiles` returns available revisions, operation dialects, allowed semantic headers and query settings, JSON schemas for operation defaults, and whether each profile may serve [strict routes](routing.md#route-fidelity). Selecting a profile determines which capabilities the connector offers by default.

## Choose a profile

Use a [read-scoped management token](../operate/automation.md#connect-the-cli)
to look up the profile before saving a draft. `revision` is the value for
`configuration.profile_revision`. The separate `dialect_revision` identifies
the upstream protocol. For example, the Gemini generation profile has
profile revision `1` and dialect revision `v1beta`.

```sh
olp api list_provider_profiles |
  jq '.items[] | select(.id == "gemini-generation") | {id, revision, dialect_revision, operations}'
```

A profile can support more operations than a particular account or model.
Use [credential slot validation](routing.md#provider-lifecycle) to verify the operation,
surface and mode you intend to publish.

## Built-in profiles

### Generation and completions

| Profile | Kind | Native generation address and contract |
| --- | --- | --- |
| `openai-chat`, `compatible-chat` | `openai`, `openai_compatible` | `/chat/completions` under the configured base |
| `openai-responses`, `compatible-responses` | `openai`, `openai_compatible` | `/responses` under the configured base |
| `anthropic-messages` | `anthropic` | `/messages`, Anthropic version `2023-06-01`, also serving `token_count`, `skill`, and `batch` |
| `gemini-generation` | `gemini` | `/models/{model}:generateContent` or `:streamGenerateContent`, revision `v1beta`, also serving `token_count`, `embeddings`, `context_cache`, `batch`, `image_generation`, `speech`, and `transcription` |
| `azure-v1-chat`, `azure-v1-responses` | `azure_openai` | `/openai/v1/chat/completions` or `/openai/v1/responses`, no dated `api_version` |
| `azure-legacy-chat`, `azure-legacy-responses` | `azure_openai` | `/openai/deployments/{deployment}/chat/completions` or `/openai/responses` with dated `api_version` |
| `vertex-gemini` | `vertex_ai` | Google publisher `/publishers/google`, Gemini `v1`, also serving `token_count`, `embeddings`, `fine_tuning`, `image_generation`, `speech`, and `transcription` |
| `vertex-anthropic` | `vertex_ai` | Anthropic publisher `/publishers/anthropic`, `:rawPredict` / `:streamRawPredict`, body version `vertex-2023-10-16` |
| `vertex-openai` | `vertex_ai` | `/endpoints/openapi/chat/completions` with `publisher/model` identifiers |
| `bedrock-converse` | `bedrock` | `/model/{model}/converse` or `/converse-stream`, also serving `token_count`, `embeddings`, `rerank`, `image_generation`, and `speech` |
| `bedrock-anthropic-invoke` | `bedrock` | `/model/{model}/invoke` or `/invoke-with-response-stream`, body version `bedrock-2023-05-31`, serving `bedrock_invoke` and `generation` |
| `bedrock-invoke` | `bedrock` | Qualified model-specific native Invoke surface (`bedrock_invoke`), with no generation or Chat fallback |
| `sagemaker-openai-chat` | `sagemaker` | `/endpoints/{endpoint}[/inference-components/{component}]/openai/v1/chat/completions` |
| `watsonx-chat` | `watsonx` | `/ml/v1/text/chat` or `/ml/v1/text/chat_stream` with IBM Cloud IAM authentication |
| `openai-completions`, `together-completions`, `tgi-completions`, `vllm-completions`, `fireworks-completions` | `openai`, `openai_compatible` | Legacy text completions at `/completions`, each pinned to its reviewed vendor |

OpenAI Chat and Responses are separate generation dialects, so a Responses profile cannot fall back to the Chat endpoint.

### Gemini hosted lifecycle and realtime

Gemini Interactions, Gemini managed agents, and Gemini Live ship as dedicated strict profiles on `gemini` with API key authentication. Interactions preserves the configured upstream version for either client path. Managed agents and Live use `v1beta`. Native duplex realtime sessions for xAI, Vertex AI Live, and Bedrock Nova Sonic likewise ship as dedicated strict profiles. None of these profiles admit `operation_defaults` or model binding defaults.

| Profile | Kind | Transport | Operation and surface | Upstream contract |
| --- | --- | --- | --- | --- |
| `gemini-interactions` | `gemini` | `http` | `generation` on `gemini` | `/interactions` under the configured endpoint via `/gemini/v1/interactions` or `/gemini/v1beta/interactions` |
| `gemini-agents` | `gemini` | `http` | `agent_resource` on `gemini` | Managed agent resources via `/gemini/v1beta/agents` |
| `gemini-live` | `gemini` | `websocket` | `realtime` on `gemini` | `BidiGenerateContent` WebSocket via `/gemini/ws/...` and `/ws/...` |
| `xai-realtime` | `openai_compatible` | `websocket` | `realtime` on `native` | `/realtime?model={model}` via `/native/xai-realtime/sessions/{route}` |
| `vertex-realtime` | `vertex_ai` | `websocket` | `realtime` on `native` | `LlmBidiService/BidiGenerateContent` WebSocket via `/native/vertex-realtime/sessions/{route}` |
| `bedrock-realtime` | `bedrock` | `bedrock-bidi` | `realtime` on `native` | Bedrock Nova Sonic `InvokeModelWithBidirectionalStream` via `/native/bedrock-realtime/sessions/{route}` |

### Retrieval, OCR, search, and decision

Retrieval profiles are non-strict and take resource and filter rules from [cloud retrieval bindings](retrieval.md) rather than `operation_defaults` or `bindings`. OCR, search, and decision profiles are strict (`strict: true`).

| Profile | Kind | Operation | Upstream contract |
| --- | --- | --- | --- |
| `bedrock-knowledge-bases` | `bedrock` | `retrieval` | `bedrock-agent-runtime.{region}/knowledgebases/{id}/retrieve` |
| `vertex-rag-engine` | `vertex_ai` | `retrieval` | Regional Vertex AI `:retrieveContexts` |
| `azure-ai-search` | `azure_ai_search` | `retrieval` | `/indexes/{index}/docs/search?api-version=2025-09-01` (Entra scope `https://search.azure.com/.default` or `Api-Key`) |
| `vertex-document-processing-ocr` | `vertex_ai` | `ocr` | Google Cloud Document AI `/processors/{processor}:process` |
| `mistral-ocr` | `openai_compatible` | `ocr` | Mistral `/ocr` (`api_key` only) |
| `azure-document-intelligence-ocr` | `openai_compatible` | `ocr` | Azure Document Intelligence `/documentintelligence/documentModels/{model}:analyze` (`api_key` only) |
| `perplexity-search`, `tavily-search`, `exa-search`, `parallel-search`, `brave-search` | `openai_compatible` | `search` | Vendor `/search` or Brave `GET /res/v1/web/search` (`api_key` only) |
| `openai-decisions`, `gemini-decisions`, `systemone` | `openai`, `gemini`, `openai_compatible` | `decision` | OpenAI `/decisions`, Gemini `/v1beta/decisions`, or TypeSafe Jev `/systemone` |

### Embeddings, rerank, classification, scoring, and tokenization

| Profile | Kind | Operation | Upstream contract |
| --- | --- | --- | --- |
| `openai-embeddings` | `openai` | `embeddings` | `/embeddings` |
| `gemini-batch-embeddings` | `gemini` | `embeddings` | `/models/{model}:batchEmbedContents` |
| `voyage-embeddings`, `voyage-rerank` | `openai_compatible` | `embeddings`, `rerank` | Voyage `/embeddings` and `/rerank` |
| `cohere-embed-v2`, `cohere-rerank-v2`, `cohere-v2` | `openai_compatible` | `embeddings`, `rerank`, `generation` | Cohere native v2 `/embed`, `/rerank`, and `/chat` (`api_key` only; use preset `cohere-native-v2` at `https://api.cohere.ai/v2`, never `/compatibility/v1`) |
| `tei-embeddings`, `tei-sparse-embeddings`, `tei-multivector-embeddings`, `tei-rerank`, `tei-classification`, `tei-scoring`, `tei-tokenize` | `openai_compatible` | `embeddings`, `rerank`, `classification`, `scoring`, `token_count` | Hugging Face TEI `/embed`, `/embed_sparse`, `/embed_all`, `/rerank`, `/predict`, `/similarity`, `/tokenize` |
| `rerank` | `openai_compatible` | `rerank` | `/rerank` |
| `openai-moderation` | `openai` | `moderation` | `/moderations` |
| `openai-input-tokens` | `openai` | `token_count` | `/responses/input_tokens` |

For native Gemini embeddings, declare `embeddings` on the `gemini` surface in
`unary` mode. Use `gemini-generation` for `embedContent` and
`gemini-batch-embeddings` for `batchEmbedContents`. Check the
[Gemini model listing](compatibility.md#gemini-surface) to see which methods
a strict route exposes.

Cohere Embed v2 retains `texts`, multimodal `inputs`, task type, `truncate`, dimensions, and vector storage types (multi-type or non-float storage requires `raw-vector-storage/1`), while Rerank v2 retains native score spelling, ties, and search-unit billing.

### Cloud batch and native generation profiles

`vertex-batch-prediction` and `bedrock-batch-inference` are batch-only control-plane profiles on the `native` surface (profile `strict: true`) that do not enable live generation. Routes targeting them must use **`transformed` fidelity** (`strict` routes return `target_capability`). Both require nonsecret `batch_storage` with `input_uri_prefix` and `output_uri_prefix` (`gs://` on Vertex; `s3://` plus IAM `role_arn` on Bedrock). For OpenAI-compatible third-party vendors with dedicated file and batch APIs, `groq-files-batches`, `mistral-files-batches`, and `together-files-batches` serve `openai_compatible` connections with `api_key` auth.

Native generation dialects have no cross-protocol counterpart and serve `POST /native/{dialect}/models/{route}` on strict routes configured for `generation`/`native`:

- `mistral-fim` (with the `mistral` preset) calls `/v1/fim/completions` and meters streams as chat chunks ending in `[DONE]`.
- `cohere-chat-v2` (`cohere-v2` profile with `cohere-native-v2` preset) calls `/v2/chat`, preserving documents, citations, tools, and thinking, and meters billed units from `message-end`.

## Cloud providers

### Azure OpenAI

`azure_openai` speaks the OpenAI wire contract against Azure OpenAI or Azure AI Foundry resources.

- `azure-v1-chat` and `azure-v1-responses` accept a resource origin or `/openai/v1` base (including Azure AI Foundry Models at `https://{resource}.services.ai.azure.com` with the deployment name as model) and reject `api_version`, `cloud_project`, and `cloud_region`. Entra token scope is `https://ai.azure.com/.default`.
- `azure-legacy-chat` and `azure-legacy-responses` require a resource origin, dated `api_version` (`YYYY-MM-DD` or `YYYY-MM-DD-preview`), and `deployment` (in the path for Chat or body for Responses). Entra token scope is `https://cognitiveservices.azure.com/.default`.
- Authentication modes are `api_key` (`Api-Key` header), `azure_default` (ambient managed, workload, or local identity), and `azure_client_secret` (strict JSON with `tenant_id`, `client_id`, and `client_secret`). Entra tokens cache per connection fingerprint and refresh 30 seconds before expiry over a bounded identity transport.
- Legacy deployments also serve `image_generation`, `speech` (preview `api_version` such as `2025-04-01-preview`), and `transcription` on transformed routes (billable single-call validation, no streaming media, edits, variations, translation, or video). Azure v1 profiles do not serve media.
- Files, Batches, Realtime, opt-in provider-retained Responses, and retained resources (`fine_tuning`, `vector_store`, `retrieval`, `container`) follow the [compatibility matrix](compatibility.md). For Azure AI Search, use the `azure_ai_search` kind and [retrieval](retrieval.md).

### Amazon Bedrock

`bedrock` uses AWS SDK for Go v2 credential providers (`default_chain` or `static` JSON `access_key_id`, `secret_access_key`, optional `session_token`) and SigV4 signing applied after final URL, body, and semantic header construction.

- **Profiles and models**: `bedrock-converse` serves Converse, ConverseStream, CountTokens, foundation-model discovery, and InvokeModel prefix families (`amazon.titan-embed-text-*` embeddings, `amazon.titan-image-generator-*` and `stability.sd3-5-large-*` / `stability.stable-image-core-*` / `stability.stable-image-ultra-*` image generation), plus Rerank (`amazon.rerank-v1:0`, `cohere.rerank-v3-5:0` at `bedrock-agent-runtime.{region}`, billed per 100 documents). `bedrock-anthropic-invoke` unwraps bounded AWS event envelopes into native Anthropic events. `bedrock-invoke` serves native InvokeModel only.
- **Speech, retrieval, realtime, batch**: Amazon Polly speech runs on transformed `/v1/audio/speech` routes via `polly.{region}` (see [media](media.md#amazon-polly)). Retrieval uses `bedrock-knowledge-bases` (see [retrieval](retrieval.md)). Nova Sonic bidirectional streaming uses `bedrock-realtime` on `GET /native/bedrock-realtime/sessions/{route}`. Batch jobs use `bedrock-batch-inference` on a transformed route with S3 `batch_storage` and IAM `role_arn`.
- **IAM permissions**: Scope to configured resources where AWS supports it: `bedrock:ListFoundationModels`, `bedrock:InvokeModel`, `bedrock:InvokeModelWithResponseStream`, `bedrock:CountTokens`, `bedrock:Rerank`, `bedrock:InvokeModelWithBidirectionalStream`, and `polly:SynthesizeSpeech`.

#### Bedrock SDK ingress

AWS SDK clients can call `/bedrock/model/{route}/converse`, `/converse-stream`, `/invoke`, and `/invoke-with-response-stream`, where `{route}` is an OLP route slug. Incoming SigV4 signatures are never trusted as gateway auth; send `X-OLP-API-Key` or a non-SigV4 bearer token (CORS preflights must allow `X-OLP-API-Key`). OLP strips inbound `Authorization` and `X-Amz-*` headers, rewrites `{route}` to the upstream model, re-signs with the configured Bedrock credential, and CRC-validates every event-stream frame. Converse routes run through normal gateway retry/failover, while Invoke routes pin one target and credential for the route deadline. Both the bundled Helm Ingress and Vite dev proxy route `/bedrock` to the gateway. See the [Bedrock surface error contract](compatibility.md#bedrock-surface) for unary `X-Amzn-Errortype` mappings, path errors, EventStream exception frames, and failure redaction.

### Amazon SageMaker AI

`sagemaker` serves OpenAI-compatible real-time endpoints (vLLM, SGLang, or custom containers serving `/v1/chat/completions`, SSE streaming, and `/ping`) via `sagemaker-openai-chat` (revision `1`, strict Chat Completions, unary and streaming only).

- **Models**: Name single-model endpoints by endpoint name (`qwen3-4b`) or inference components on shared endpoints as `endpoint/component` (`shared/qwen-ic`). Because SageMaker has no model-list API for these endpoints, declare models explicitly; OLP sends an empty `model` field in the JSON body so containers accept the URL-selected endpoint.
- **Region, endpoint, auth**: Set `cloud_region` (defaults to `https://runtime.sagemaker.{region}.amazonaws.com`, or pass a custom VPC endpoint origin without a path). Supports `default_chain` and `static` AWS credentials. OLP locally presigns a 15-minute SigV4 `CallWithBearerToken` bearer token per request (requires `sagemaker:InvokeEndpoint` on endpoint ARNs and `sagemaker:CallWithBearerToken` on `"*"`).
- **Errors**: HTTP 424 `ModelError` responses unwrap the container's `OriginalStatusCode` and body so container 400s stay client errors and 503s can fail over.

### Google Vertex AI

`vertex_ai` requires lowercase `cloud_project` and `cloud_region` (`us-central1`, `europe-west4`, `us`, `eu`, or `global`) and rejects `deployment` and `api_version`. When `endpoint` is omitted, OLP derives Google's regional host (`aiplatform.googleapis.com` for `global`, `aiplatform.{us|eu}.rep.googleapis.com` for multi-region, `{region}-aiplatform.googleapis.com` otherwise, or `documentai.googleapis.com` / `{region}-documentai.googleapis.com` for Document AI). Vertex connections always require HTTPS/WSS on port 443 against Google's derived host with system trust roots (no custom `trust_roots_pem`). Operators declare models explicitly.

- **Authentication**: `adc` (checks `GOOGLE_APPLICATION_CREDENTIALS`, `~/.config/gcloud/application_default_credentials.json`, then GCE metadata once per process) or `service_account` (sealed Google JSON key). Both request `https://www.googleapis.com/auth/cloud-platform` over a 10s / 1 MiB transport, cache tokens up to 256 fingerprints, and refresh 30s before expiry.
- **Profiles**:
  - `vertex-gemini` (`/publishers/google`, query `$xgafv`): `:generateContent`, `:streamGenerateContent?alt=sse`, `:countTokens` (costless default probe), `:predict` embeddings, media (see [media](media.md#gemini-on-the-gemini-api-and-vertex)), and supervised fine-tuning under `/native/vertex-tuning/jobs` (requires `allow_provider_state` and `options.tuning_dataset_uri_prefixes`, up to 32 `gs://` prefixes; refuses `customBaseModel`, `distillationSpec`, `preferenceOptimizationSpec`, `evaluationConfig`, and reserved correlation labels).
  - `vertex-anthropic` (`/publishers/anthropic`, header `Anthropic-Beta`, query `$xgafv`): `:rawPredict` / `:streamRawPredict`, strips `model` from body, injects `anthropic_version: vertex-2023-10-16`, and maps strict `Anthropic-Version: 2023-06-01` headers. Conflicting caller `Anthropic-Beta` values are refused.
  - `vertex-openai` (`/endpoints/openapi`): OpenAI Chat Completions for Google and MaaS models using `publisher/model` identifiers (for example `meta/llama-4-scout-17b-16e-instruct-maas`).
  - `vertex-rag-engine`: Query-only RAG corpus retrieval via [retrieval bindings](retrieval.md).
  - `vertex-realtime`: Strict WebSocket sessions at `GET /native/vertex-realtime/sessions/{route}` dialing `LlmBidiService/BidiGenerateContent`. Rewrites `/setup/model` to the full Vertex model path, refuses `sessionResumption.handle`, refuses combined audio transcription alongside generated output (transcription-only requires empty `generationConfig.responseModalities`), and returns `409 session_exposure_unresolved` if a prior session ended billing-uncertain.
  - `vertex-document-processing-ocr`: Serves Google Cloud Document AI `/processors/{processor}:process` via `POST /native/vertex-document-processing-ocr/models/{route}`, where `{route}` is the OLP route slug and the route target's model ID is the Document AI processor ID. Accepts `rawDocument` or `gcsDocument` (within `options.document_uri_prefixes`, up to 32 `gs://` prefixes), PDF and common image MIME types, rejects embedded binary response payloads, and meters returned pages as media units.
  - `vertex-batch-prediction`: Batch-only profile served via `/native/vertex-batch-prediction/batch-jobs` on a **transformed** route named in `X-OLP-Route`. Requires `gs://` `batch_storage`, refuses `timeout_hours`, attaches `labels.olp_submission` for crash-safe adoption, and settles `prediction*.jsonl` outputs pinned by GCS generation.

### IBM watsonx.ai

`watsonx` adapts OpenAI Chat Completions onto IBM's `/ml/v1/text/chat` and `/ml/v1/text/chat_stream` API on **transformed** routes across OpenAI, Anthropic, and Gemini ingress surfaces (no Bedrock, native, or strict profile).

- **Configuration**: `profile_id: watsonx-chat` (revision `1`), `cloud_region` (e.g. `us-south`, `eu-de`), `cloud_project`, optional private `endpoint` origin (defaults to `https://{region}.ml.cloud.ibm.com`), and `api_version` query date (default `2025-10-25`). Discovery lists chat models via `/ml/v1/foundation_model_specs`.
- **Translation & errors**: Maps `model` -> `model_id`, injects `project_id`, maps `tool_choice` modes to `tool_choice_option`, terminates streams on the final usage chunk, strips watsonx-extra fields, and refuses undocumented Chat fields (`logit_bias`, `user`, `parallel_tool_calls`). Classifies attempts from the first error in watsonx's error list.
- **Authentication**: `ibm_iam` exchanges an IBM Cloud API key at `https://iam.cloud.ibm.com/identity/token` and caches tokens until four-fifths of their lifetime. Cloud Pak for Data is unsupported.

## Defaults, bindings and semantic configuration

Providers can layer `options.operation_defaults`, per-model `options.bindings` (model/deployment, declared `principal_id`, snapshot, region, resource scope, and operation defaults), `options.semantic_headers`, and `options.query_settings` (`$xgafv` on Google profiles, matching `api-version` on legacy Azure):

```json
{
  "kind": "anthropic",
  "profile_id": "anthropic-messages",
  "profile_revision": "1",
  "auth_mode": "api_key",
  "endpoint": "https://api.anthropic.com/v1",
  "options": {
    "semantic_headers": { "Anthropic-Version": "2023-06-01" },
    "operation_defaults": {
      "generation": {
        "dialect": "anthropic-messages",
        "values": { "temperature": 0.5 }
      }
    },
    "bindings": {
      "logical-model": {
        "model": "configured-native-model-id",
        "principal_id": "operator-declared-upstream-account",
        "defaults": {
          "generation": {
            "dialect": "anthropic-messages",
            "values": { "temperature": 0.25 }
          }
        }
      }
    }
  }
}
```

Provider defaults apply first, then binding overrides, and explicit caller fields always win (including `null`, `0`, `false`, or `[]`). For reranking, omitting `return_documents` preserves the configured default. Send `false` to suppress documents explicitly. Arrays, tools, and schemas replace atomically. Explicit native extensions belong in `native_options` and cannot override identity, routing, or auth authority. Semantic headers are separate from encrypted API credentials and reject reserved authorization, host, hop-by-hop, and tracing headers. On plugin grants, the [observed principal](plugins.md#re-enrolling-and-the-observed-principal) supersedes any declared `principal_id`.

### Health policy overrides

Optional `options.health_policy` (`HealthPolicyOverride`) overrides any subset of the six installation-wide circuit-breaker and cooldown thresholds for a single provider connection (`failure_threshold`, `failure_window_seconds`, `circuit_open_seconds`, `rate_limit_cooldown_seconds`, `max_cooldown_seconds`, and `credential_cooldown_seconds`). Omitted or `null` fields inherit the installation defaults, and an empty `health_policy` object normalizes to `null`. See [health policy and failover thresholds](routing.md#health-policy-and-failover-thresholds) for defaults, valid ranges, and validation rules.

## Secure connection options

`options.network` configures per-provider transport, proxy, TLS trust, and pool bounds:

| Field | Contract |
| --- | --- |
| `proxy_url` | HTTP/HTTPS CONNECT or SOCKS5 (`socks5`, or `socks5h` only when strict egress is off) proxy origin with no userinfo, path, query, or fragment |
| `trust_roots_pem` | Public certificate PEM augmenting system trust, rejecting private-key blocks |
| `credential_id` | Provider-owned encrypted network credential version UUID |
| `connect_timeout_ms`, `tls_handshake_timeout_ms` | 1 to 120000 ms |
| `response_header_timeout_ms` | 1 to 600000 ms |
| `idle_conn_timeout_ms` | 1 to 3600000 ms |
| `max_idle_conns`, `max_idle_conns_per_host`, `max_conns_per_host` | 1 to 4096 (defaults when unset: 256, 128, 512) |

If set together, `max_idle_conns_per_host` cannot exceed either `max_idle_conns` or `max_conns_per_host`. When a slot's `max_conns_per_host` pool fills over HTTP/1.1, extra requests wait inside the transport without emitting an admission error or opening a circuit. Raise `max_conns_per_host` and `max_idle_conns_per_host` or add slots/providers for high concurrency (see [provider connection capacity](../operate/deployment.md#provider-connection-capacity)).

Use `socks5` to resolve the target locally, or `socks5h` to let the proxy resolve the hostname when `OLP_EGRESS_STRICT=false`. With [strict egress](../operate/configuration.md#provider-egress-policy) (`OLP_EGRESS_STRICT=true`), OLP rejects `socks5h://` proxy URLs (use `socks5://` instead), checks both the proxy and destination locally, and sends resolved IP literals to HTTP CONNECT and SOCKS5 tunnels (while TLS still verifies the original hostname via SNI). Without strict egress, the standard HTTP transport can use environment proxy settings when there is no explicit proxy or client certificate.

The standard transport requires TLS 1.2 or newer for HTTPS. Custom trust roots augment system roots for both proxy and target TLS. Only the target receives the client certificate. Connection pools are isolated by provider, revision and credential scope.

Create network credentials with `POST /api/v1/providers/{provider_id}/network-credentials`. Use the optional `If-Match` and `Idempotency-Key` headers to check the provider ETag and protect retries. The `credential` field is a **JSON-encoded string** containing proxy credentials, a matching `client_certificate_pem` and `client_key_pem` pair, or both. For example, a proxy credential request body looks like this.

```json
{"credential":"{\"proxy_username\":\"proxy-user\",\"proxy_password\":\"REPLACE_ME\"}"}
```

Set `options.network.credential_id` to the returned `credential_id`. In [configuration promotion](../operate/automation.md#configuration-promotion), network credentials export as `network_credential_ref` (`<provider>/network`) bound via `secret_bindings`. Gateways using `OLP_CONNECTOR_CONFIG_FILE` can mount `network_credential_file` beside `credential_file` (see [mounted connectors](../operate/configuration.md#mounted-connectors)).

## External provider credentials

To keep a secret in AWS, Google Cloud, Azure or HashiCorp Vault, supply a
[`credential_reference`](../operate/external-secrets.md#pinned-provider-references)
when creating the provider or changing a slot. Pin the version for repeatable
activation. For Azure, the [Key Vault URL](../operate/external-secrets.md#azure-key-vault-urls)
identifies the secret separately from the model deployment endpoint. Check
access from each gateway that will install the release.

## Credential destination changes

Stored static credentials bind to a provider's authentication and destination boundary. While any credential version remains unrevoked, changing the provider's kind, authentication mode, endpoint, cloud context, profile, credential headers, proxy, or TLS trust roots requires creating a new provider or revoking all existing credential versions first (model, quota, timeout, and `options.health_policy` edits preserve the connection fingerprint and remain allowed without revoking stored credentials). Grant enrollments also record both the plugin digest and profile ID, so changing either requires re-enrollment before probing, validating, or activating, while published revisions keep their historical serving configuration and unexpired retained resources remain refreshable until expiry or explicit revocation.
