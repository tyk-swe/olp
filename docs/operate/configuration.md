# Configuration reference

This reference covers configuration for the OLP server processes. Remote administration clients use `OLP_MANAGEMENT_URL` and `OLP_MANAGEMENT_TOKEN_FILE` instead, as described in [management automation](automation.md).

Server settings come from environment variables or command-line flags, with flags taking precedence. Run `olp <subcommand> --help` to inspect the flags accepted by the installed binary. [`cmd/olp/config_flags.go`](../../cmd/olp/config_flags.go) registers the flags and defaults and resolves file-backed values. [`cmd/olp/config.go`](../../cmd/olp/config.go) maps each flag to its environment variable (for example, `--log-level` to `OLP_LOG_LEVEL`), ignores empty environment values and validates the full configuration.

The tables show binary defaults. Compose and Helm override several of them. For database and Valkey URLs, the authentication key, the master key and the setup token, a configured `_FILE` path takes precedence over the inline value. Use mounted files for production secrets.

## Runtime variables

| Variable | Default | Purpose |
| --- | --- | --- |
| `OLP_DATABASE_URL` | required | Primary PostgreSQL connection URL. |
| `OLP_DATABASE_URL_FILE` | unset | Mounted file holding the primary PostgreSQL URL. |
| `OLP_DATABASE_PASSWORD_FILE` | unset | Mounted PostgreSQL password injected when `OLP_DATABASE_URL` omits a password and passfile and `PGPASSWORD` is unset. Compose sets this for its bundled database. |
| `OLP_DATABASE_PASSWORD_FILE_URL` | unset | Restricts `OLP_DATABASE_PASSWORD_FILE` injection to connections whose resolved host, port, database, and user match this URL. Connection options such as `sslmode` may differ, and all fallback hosts must match. |
| `OLP_DATABASE_READ_URL` | unset | Optional regional PostgreSQL read replica for runtime release and key or credential authority reads. Writes and historical secret reads stay on the primary, and replica delay consumes the 60-second authority budget. See [regional deployment](deployment.md#regional-read-replicas). |
| `OLP_DATABASE_READ_URL_FILE` | unset | Mounted file holding the read-replica URL. |
| `OLP_RUNTIME_ROLE` | unset | Existing PostgreSQL runtime login granted schema, table, and sequence access by `olp migrate` (same as `--runtime-role`). |
| `OLP_REGION` | unset | Deployment region name for regional rate and concurrency overrides, regional cost-reconciliation leadership, and provider locality. Use 1 to 100 ASCII letters, digits, periods, underscores or hyphens, starting with a letter or digit. Use the same name across gateways and workers sharing a Valkey. See [regional fleets](deployment.md#regional-fleets). |
| `OLP_DATABASE_MAX_CONNECTIONS` | `20` | Pool size from 1 to 10000, excluding detached worker sessions. See [connection budget](deployment.md#production-example-and-connection-budget). |
| `OLP_DATABASE_DISABLE_SESSION_PARAMS` | `false` | Environment only. Set to `true` to skip default PostgreSQL session timeout startup parameters (`statement_timeout`, `lock_timeout`, `idle_in_transaction_session_timeout`), for example when connecting through a pooler that rejects them. |
| `OLP_VALKEY_URL` | optional for `all`, `gateway`, `control`, required for `worker` | Coordination URL (`redis://`, `rediss://`, `valkey://` or `valkeys://`) for installation-scoped limits, hints, and streams. |
| `OLP_VALKEY_URL_FILE` | unset | Mounted file holding the coordination Valkey URL. |
| `OLP_VALKEY_TLS_CA_FILE` | unset | PEM trust roots for coordination Valkey TLS. Requires `OLP_VALKEY_URL` with a `rediss://` or `valkeys://` URL. |
| `OLP_CACHE_VALKEY_URL` | unset | Response cache URL using the same schemes as `OLP_VALKEY_URL`. Use a dedicated evicting server to keep cache eviction separate from coordination data. |
| `OLP_CACHE_VALKEY_URL_FILE` | unset | Mounted file holding the response-cache Valkey URL. |
| `OLP_CACHE_VALKEY_TLS_CA_FILE` | unset | PEM trust roots for response-cache Valkey TLS. Requires `OLP_CACHE_VALKEY_URL` with a `rediss://` or `valkeys://` URL. |
| `OLP_LISTEN_ADDR` | `127.0.0.1:8080` | Public listener address and port. Containers override this to `0.0.0.0:8080`. |
| `OLP_OBSERVABILITY_LISTEN_ADDR` | `127.0.0.1:9090` | Private health and metrics listener address and port. |
| `OLP_OTLP_TRACES_ENDPOINT` | unset | Complete HTTP or HTTPS endpoint for outbound trace export. Leaving it unset disables local tracing. [Inbound OTLP batches](observability.md#inbound-otlp-trace-ingestion) use separate key permissions. |
| `OLP_OTLP_HEADERS_FILE` | unset | Mounted JSON object of additional OTLP exporter headers, read only when tracing is enabled. |
| `OLP_TRACE_SAMPLE_RATIO` | `1.0` | Finite sampling ratio from `0.0` through `1.0` for locally rooted traces. Startup rejects `NaN` and out-of-range values. |
| `OLP_TRACE_KEEP_ERRORS` | `false` | Retain locally rooted traces ending in a request error even when ratio sampling skips them. |
| `OLP_TRACE_KEEP_SLOWER_THAN` | `0s` | Retain locally rooted traces exceeding this duration. Zero disables the duration check. |
| `OLP_TRACE_PROPAGATE_UPSTREAM` | `true` | Injects the current W3C trace context into provider attempts. |
| `OLP_TRACE_ACCEPT_INBOUND` | `true` | Accepts a valid inbound W3C trace context as the request parent. |
| `OLP_HTTP_MAX_CONNECTIONS` | `1024` | Admitted TCP connections per listener from 1 to 100000. |
| `OLP_HTTP_MAX_IN_FLIGHT_INFERENCE_REQUESTS` | `256` | Inference work admission limit from 1 to 100000. Excess work queues when enabled or returns HTTP 503. |
| `OLP_HTTP_MAX_IN_FLIGHT_MANAGEMENT_REQUESTS` | `32` | Management and console work admission limit from 1 to 100000. |
| `OLP_HTTP_ADMISSION_QUEUE_DEPTH` | `0` | Inference requests allowed to wait for a full pool from 0 to 100000, dequeued weighted fair by priority. Setting `0` returns HTTP 503 immediately. |
| `OLP_HTTP_ADMISSION_QUEUE_TIMEOUT` | `2s` | Longest wait in the admission queue from `1ms` to `1m`, never exceeding the route deadline. |
| `OLP_HTTP_MAX_IN_FLIGHT_SHADOW_REQUESTS` | `16` | Mirrored shadow attempts in flight per gateway from 1 to 100000. Excess mirrors are dropped and never queued. |
| `OLP_HTTP_CONNECTION_MAX_AGE_SECONDS` | `0` | Connection lifetime in seconds from 1 to 86400. Zero disables age-based draining. Compose and Helm set 300. |
| `OLP_HTTP_CONNECTION_DRAIN_TIMEOUT_SECONDS` | `30` | Grace period in seconds from 1 to 600 for draining connections. |
| `OLP_PUBLIC_ORIGIN` | `http://127.0.0.1:8080` | Trusted browser origin for OIDC redirects, SAML, WebAuthn, and generated links. |
| `OLP_LOCAL_LOGIN_ENABLED` | `true` | Password sign-in requires both this flag and the `auth.local_login_enabled` installation setting. |
| `OLP_PRICING_AUTO_SEED_CATALOG` | `true` | Automatically seeds the bundled signed reference catalog as a system-attributed pricing source, snapshot, and Revision 1 at startup in `all`, `control`, or `worker` mode when pricing is empty. Set to `false` to disable automatic Revision 1 catalog seeding. |
| `OLP_TRUSTED_PROXY_CIDRS` | empty | Comma-separated proxy addresses or CIDRs permitted to supply `X-Forwarded-For`. |
| `OLP_MANAGEMENT_ALLOWED_CIDRS` | empty | Comma-separated client addresses or CIDRs allowed to reach management endpoints and the console, resolved through trusted proxies. Empty allows all clients. See [Management network restrictions](../use/access.md#management-network-restrictions). |
| `OLP_GATEWAY_CORS_ALLOWED_ORIGINS` | empty | Comma-separated HTTP(S) origins allowed to call inference cross-origin. Accepts exact origins, subdomain patterns such as `https://*.example.com`, or `*` for all origins. The management API stays same-origin. |
| `OLP_EGRESS_STRICT` | `false` | Set to `true` to restrict [provider egress](#provider-egress-policy) to public HTTPS destinations plus the exceptions below. |
| `OLP_PROVIDER_EGRESS_ALLOW_CIDRS` | empty | In strict mode, comma-separated addresses or CIDRs to allow in addition to public addresses. |
| `OLP_PROVIDER_EGRESS_ALLOW_HTTP_HOSTS` | empty | In strict mode, comma-separated hostnames or IP literals whose endpoints may use plain HTTP. |
| `OLP_HTTP_MAX_JSON_BODY_BYTES` | `33554432` | Largest JSON request body before and after gzip inflation, from 64 KiB to 128 MiB. Compose and Helm set 2 MiB. |
| `OLP_HTTP_MAX_MEDIA_BODY_BYTES` | `67108864` | Largest raw or multipart media request body, from 1 MiB to 1 GiB. See [Body size caps](#body-size-caps). |
| `OLP_HTTP_MAX_INLINE_MEDIA_ITEMS` | `32` | Inline base64 media items per JSON request, from 1 to 256. Compose and Helm set 4. |
| `OLP_HTTP_MAX_INLINE_MEDIA_ITEM_BYTES` | `10485760` | Decoded size cap for one inline media item, from 1 KiB to the inline total. Compose and Helm set 1 MiB. |
| `OLP_HTTP_MAX_INLINE_MEDIA_TOTAL_BYTES` | `20971520` | Decoded size cap for all inline media in a request, from the per-item cap to 128 MiB. Compose and Helm set 2 MiB. |
| `OLP_PROVIDER_MAX_RESPONSE_BYTES` | `16777216` | Largest provider response body buffered for non-streaming operations, including a stream aggregated for a non-streaming caller, from 1 MiB to 256 MiB. |
| `OLP_PROVIDER_MAX_EVENT_BYTES` | `1048576` | Largest single streamed provider event, from 64 KiB up to `OLP_PROVIDER_MAX_RESPONSE_BYTES`. |
| `OLP_CONSOLE_DIR` | `console/build` | Directory containing built static console assets. |
| `OLP_MEDIA_SPOOL_DIR` | unset | On-disk media spool directory. Defaults to `olp-media-spool` inside the system temporary directory. |
| `OLP_MEDIA_SPOOL_CAPACITY_BYTES` | `1073741824` | On-disk spool capacity (default 1 GiB, minimum 16 MiB and at least twice the media body cap). The spool also caps uploads and pending cleanups at 4,096 files in total. |
| `OLP_CONNECTOR_CONFIG_FILE` | unset | Optional file-backed connector configuration path. |
| `OLP_MCP_EXECUTABLE_DIR` | unset | Experimental. Absolute directory inside the container image holding native stdio MCP executables. Setting this variable enables [experimental stdio MCP executables](../use/agents.md#experimental-stdio-executables). |
| `OLP_LOG_LEVEL` | `info` | JSON log severity (`debug`, `info`, `warn`, or `error`). |
| `OLP_SHUTDOWN_TIMEOUT` | `30s` | Shared HTTP, metadata, delivery, and worker shutdown budget from `1ms` to `10m`. |
| `OLP_DEPENDENCY_REQUEST_TIMEOUT` | `2s` | Per-request dependency deadline from `1ms` to `10m`. |
| `OLP_STARTUP_TIMEOUT` | `10s` | Startup and ordinary maintenance deadline from `1ms` to `10m`. Includes the first synchronous runtime refresh. `olp migrate` and `olp master-key reencrypt` use a separate 30-minute deadline. Background refresh continues through request drain. |
| `OLP_METRICS_TENANT_LABELS` | empty | Optional comma-separated business-metric tenant labels chosen from `project`, `key`, and `end_user`. Empty keeps only the default labels for each metric. Request, attempt and overhead duration histograms omit tenant labels. |
| `OLP_METRICS_SERIES_CAP` | `20000` | Per-process cap on active business-metric series from 64 to 1000000. Overflow increments `olp_metrics_series_overflow_total`. |

### External secret and ambient variables

For Azure Key Vault, use the [vault URL for your cloud](external-secrets.md#azure-key-vault-urls).
Azure Key Vault and HashiCorp Vault data requests use the provider egress policy and refuse redirects. AWS and Google Cloud requests and Azure identity requests use the default HTTP transport.
The `OLP_VAULT_*` settings below apply only to HashiCorp Vault.

When resolving external secrets or workload-identity wrapped master keys from HashiCorp Vault (`internal/platform/secrets/store/vault.go`), OLP reads four dedicated environment variables rather than storing Vault access tokens in database references.

| Variable | Default | Purpose |
| --- | --- | --- |
| `OLP_VAULT_ADDR` | unset | Trusted HashiCorp Vault `http://` or `https://` origin without userinfo, path, query, or fragment. Must match the scheme and host of any Vault secret reference before OLP opens the JWT file. |
| `OLP_VAULT_ROLE` | unset | Vault JWT or Kubernetes authentication role name (up to 128 bytes). |
| `OLP_VAULT_JWT_FILE` | unset | Regular file holding the projected workload identity JWT (up to 32 KiB). |
| `OLP_VAULT_AUTH_MOUNT` | `jwt` | Vault authentication mount used at `/v1/auth/<mount>/login`. Each slash-separated segment accepts ASCII letters, digits, underscores and hyphens. |

OLP and its integrated cloud SDKs also observe a small set of standard ambient environment variables.

| Variable | Purpose |
| --- | --- |
| `PGPASSWORD` | When non-empty, suppresses `OLP_DATABASE_PASSWORD_FILE` injection and passes the password directly to PostgreSQL connections. |
| `HOSTNAME` | Identifies the gateway process instance and builds the Valkey stream consumer identity on workers. |
| `AWS_REGION`, `AWS_DEFAULT_REGION` | Fallback AWS region for S3 object-store export sinks when neither the sink credential nor the endpoint sets a region, alongside standard AWS SDK default credential chain behavior. |
| `AWS_CONTAINER_CREDENTIALS_FULL_URI`, `AWS_EC2_METADATA_SERVICE_ENDPOINT` | Optional AWS container or EC2 instance metadata endpoints observed by cloud connector credential resolution (`internal/connectors/cloud/transport.go`). |
| `GOOGLE_APPLICATION_CREDENTIALS`, `GCE_METADATA_HOST` | Service-account JSON file path and optional metadata host read by Google Application Default Credentials for Vertex AI connectors, Google billing imports, and Google Cloud Secret Manager. |
| `AZURE_TENANT_ID`, `AZURE_FEDERATED_TOKEN_FILE`, `AZURE_CLIENT_ID` | Selects Azure workload identity federation when `AZURE_FEDERATED_TOKEN_FILE` is set (together with `AZURE_TENANT_ID` and `AZURE_CLIENT_ID`), or specifies a user-assigned managed identity client ID through `AZURE_CLIENT_ID` for Azure Key Vault secret resolution. |
| `IDENTITY_ENDPOINT`, `MSI_ENDPOINT`, `IMDS_ENDPOINT`, `AZURE_AUTHORITY_HOST` | Optional Azure managed-identity and authority endpoints observed by cloud connector credential resolution (`internal/connectors/cloud/transport.go`). |
| `CODEX_HOME` | Directory where `olp code-setup` reads and writes `config.toml` (defaults to `~/.codex`). |

When age-based draining is enabled and the connection reaches its maximum age, the server stops admitting new requests on that connection and sends HTTP/2 GOAWAY. Existing streams have the configured drain interval to finish before the connection closes. SIGTERM stops admission and gives HTTP, metadata delivery, and workers one shared shutdown budget. Keep `OLP_SHUTDOWN_TIMEOUT` below the deployment termination grace period minus its pre-stop delay because forced termination can leave accounting completeness gaps.

The CLI loopback listener default is intentional, and Compose and Helm set their container listeners explicitly. Keep the observability listener private and list only trusted peers in `OLP_TRUSTED_PROXY_CIDRS`.

Tracing activates only when `OLP_OTLP_TRACES_ENDPOINT` is set. Supply the complete URL, such as `https://collector.example.com/v1/traces`, because OLP does not rewrite its path. Endpoint userinfo and fragments are rejected. Tracing exports spans only, while Prometheus metrics and JSON logs keep their own destinations.

Exporter credentials belong in `OLP_OTLP_HEADERS_FILE`, formatted as a UTF-8 JSON object of valid HTTP header names and values such as `{"x-scope-orgid":"tenant-a"}`. Restrict read access as for the key files below. Without a header file, OLP uses the first nonempty variable in order, `OTEL_EXPORTER_OTLP_TRACES_HEADERS` then `OTEL_EXPORTER_OTLP_HEADERS`. Supply comma-separated `name=value` pairs with percent-encoded values. Invalid endpoints, ratios, or header files fail startup.

Inbound `traceparent` headers are accepted only when both tracing and inbound acceptance are enabled, and an invalid header starts a fresh local trace. Caller `tracestate` is discarded. Upstream propagation sends fresh span headers and never exporter credentials. Spans carry only allowlisted identifiers, classification, timing, usage, and pricing, with no prompts, outputs, tool payloads, raw headers, or provider error bodies. `olp.request_id` always records the durable UUID minted by OLP rather than a caller-supplied `X-Request-Id`. See [tracing operations](observability.md#distributed-tracing) for sampling, monitoring, and local Jaeger exploration.

Request and attempt spans also record OpenTelemetry GenAI semantic convention keys pinned at schema `1.41.0` (`gen_ai.operation.name`, `gen_ai.provider.name`, `gen_ai.request.model`, `gen_ai.response.model`, `gen_ai.response.finish_reasons`, `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens`, and `gen_ai.tool.name` on tool spans), a convention set still in development upstream. `gen_ai.request.model` records the route slug named by the caller, while `gen_ai.response.model`, finish reasons, and token counts appear only when reported by the provider. Provider and operation names use the conventions' well-known values where a provider kind or surface maps to one (`openai`, `anthropic`, `gcp.gemini`, `gcp.vertex_ai`, `aws.bedrock`, `azure.ai.openai`, `ibm.watsonx.ai`, and operations `chat`, `generate_content`, `text_completion`, `embeddings`, `execute_tool`), falling back to OLP's own names otherwise. Prompt, output, and tool payload capture stays out of spans.

All HTTP modes (`all`, `gateway`, and `control`) require PostgreSQL and the authentication HMAC key. Configure Valkey for production because without it runtime hints fall back to polling and hard-limited keys fail closed. `worker` requires Valkey and exposes only the private observability listener, while `migrate` and `doctor` bind no listener. `olp doctor` verifies Valkey connectivity whenever `OLP_VALKEY_URL` is configured. See [process modes](../develop/architecture.md#process-modes) for worker and connector requirements.

## File-based secrets

Mount regular files containing 1 to 65,536 bytes. Restrict access to the processes that need them, for example with mode `0400` or `0440`. The file reader follows symlinks and leaves permission checks to the operating system. For local use, the server also accepts `OLP_AUTH_HMAC_KEY`, `OLP_MASTER_KEY` and `OLP_BOOTSTRAP_TOKEN` inline. Workers require both the HMAC and master keys even when using mounted connectors.

| File variable | Used by | File contents |
| --- | --- | --- |
| `OLP_MASTER_KEY_FILE` | `all`, `control`, `worker`, `gateway` unless using only mounted connectors, `doctor`, `master-key` | JSON master-key ring shown below, or a single 32-byte key encoded as hex or base64 for version 1. Also supports [workload-identity wrapped keys](external-secrets.md). |
| `OLP_AUTH_HMAC_KEY_FILE` | `all`, `gateway`, `control`, `worker`, `doctor`, `master-key` | 32 random bytes encoded as hexadecimal or standard base64. |
| `OLP_BOOTSTRAP_TOKEN_FILE` | First-owner setup on `all` or `control` | Random 32 to 256 byte token for one-time owner setup. Read on every setup attempt so it can be mounted after startup or removed after setup. A missing, unreadable, or wrongly sized file makes setup report that no token is configured. |
| `OLP_OTLP_HEADERS_FILE` | Processes with trace export enabled | Optional JSON object of OTLP exporter headers. |

```json
{
  "active_version": 1,
  "keys": [
    { "version": 1, "key": "<32 random bytes encoded as hex or base64>" }
  ]
}
```

A master-key ring holds from 1 to 32 distinct positive versions. Keep the authentication HMAC key stable because its installation fingerprint prevents accidental replacement and replacing it invalidates stored API-key and bootstrap-token digests. Preserve both key files for recovery and follow the [key rotation procedure](operations.md#master-key-rotation-and-recovery) before retiring any master-key version.

Compose generates these files on first start as described in [Getting Started](../getting-started.md#install-olp). For local scripts, `source scripts/secrets.sh <private-directory>` creates missing secret files without printing their contents, and `olp init-secrets --dir APP_DIR --database-dir DB_DIR` creates the same set as Compose without overwriting existing files. Production secret distribution remains the operator's responsibility. The generated `olp_plugin_proxy_token` authenticates the Docker proxy client.

## Managed plugin runners

The [provider plugin runtime](../use/code-provider-plugins.md#deployment-requirements) uses Docker in Compose. Helm enables Kubernetes runners when `pluginRuntime.enabled` is true. When a driver is enabled, configure both internal URLs so runners can reach the control service and egress proxy.

| Variable | Binary default | Purpose |
| --- | --- | --- |
| `OLP_PLUGIN_RUNTIME_DRIVER` | `none` | Managed runner driver, either `none`, `docker` or `kubernetes`. |
| `OLP_PLUGIN_RUNNER_IMAGE` | `ghcr.io/tyk-swe/olp-runner:<version>` | Image for managed runners, also read by the Docker proxy. |
| `OLP_PLUGIN_K8S_NAMESPACE` | `olp-plugins` | Namespace for managed Kubernetes pods. |
| `OLP_PLUGIN_CONTROL_INTERNAL_URL` | unset | Internal control URL. Compose uses `http://olp:8080`. |
| `OLP_PLUGIN_EGRESS_PROXY_LISTEN_ADDR` | `0.0.0.0:8081` | Internal listener for runner egress. |
| `OLP_PLUGIN_EGRESS_PROXY_URL` | unset | Egress URL reachable from the runner. Compose uses `http://olp:8081`. |
| `OLP_PLUGIN_IDLE_TIMEOUT` | `15m` | Time before an idle runner sleeps. Zero disables idle sleep. |
| `OLP_PLUGIN_WAKE_TIMEOUT` | `20s` | Positive duration to wait for startup. |
| `OLP_PLUGIN_MAX_CONTAINERS` | `32` | Positive limit on managed containers. |
| `OLP_PLUGIN_DOCKER_PROXY_URL` | unset | Required for Docker. Compose uses `http://plugin-docker-proxy:2375`. |
| `OLP_PLUGIN_DOCKER_PROXY_TOKEN_FILE` | unset | Token file required by both the Docker client and the proxy. |

The separate `olp plugin-docker-proxy` command also reads `OLP_PLUGIN_DOCKER_PROXY_LISTEN_ADDR` (default `0.0.0.0:2375`), `OLP_PLUGIN_DOCKER_ENGINE_URL` (default `unix:///var/run/docker.sock`), `OLP_PLUGIN_DOCKER_SCOPE` (default `olp`) and `OLP_PLUGIN_DOCKER_NETWORK` (required dedicated internal network; Compose defaults it to `openllmproxy_olp-plugin-isolated`). Keep the proxy listener private.

## Compose-only variables

The base [Compose file](../../deploy/compose.yaml) uses `OLP_IMAGE` to override its versioned image. The [quickstart build overlay](../../deploy/compose.build.yaml) selects `openllmproxy:dev` instead. `OLP_HOST_PORT` sets the published port and determines the default `OLP_PUBLIC_ORIGIN`. The server itself reads neither `OLP_IMAGE` nor `OLP_HOST_PORT`.

The [provider plugin proxy](../use/code-provider-plugins.md#deployment-requirements) mounts the host socket at `OLP_DOCKER_SOCKET_PATH` (default `/var/run/docker.sock`) and uses supplementary group `OLP_DOCKER_SOCKET_GID` (default `998`). Only the proxy mounts the socket.

Only variables referenced in the selected Compose files reach the containers. With a root `.env`, use `docker compose --env-file .env -f deploy/compose.yaml config --services` to check the selected services without printing their environment.

Compose supplies the generated password for its bundled database URL, while a custom `OLP_DATABASE_URL` provides its own credentials such as a `passfile` query parameter referencing a mounted PostgreSQL password file. The tracing overlay `deploy/compose.tracing.yaml` reads `OLP_TRACE_SAMPLE_RATIO`, `OLP_TRACE_KEEP_ERRORS`, `OLP_TRACE_KEEP_SLOWER_THAN`, `OLP_TRACE_PROPAGATE_UPSTREAM`, and `OLP_TRACE_ACCEPT_INBOUND` from `.env`, and leaving them empty preserves the binary defaults.

## OpenAI-compatible provider presets

Provider error decoding follows the [reviewed vendor contracts](../use/routing.md#reviewed-vendor-contracts).
The catalog declares `ErrorFormat` as `aws_smithy` for `amazon-bedrock` and
`amazon-sagemaker`, `cohere` for `cohere` and `cohere-native-v2`, `mistral` for
`mistral`, and `voyage` for `voyage`. An empty value selects the OpenAI default.

The release-owned wizard catalog resolves a reviewed HTTPS endpoint and `api_key` authentication into ordinary `openai_compatible` fields. Self-hosted runtimes (`tgi`, `vllm`, `ollama`, `lmstudio`, `llamacpp`, `infinity`, and `docker-model-runner`) are the exception and start unauthenticated at a placeholder endpoint that the operator replaces with their server address. Account-scoped platforms (`azure-document-intelligence`, `databricks`, `snowflake-cortex`, and `cloudflare-workers-ai`) also start with a placeholder endpoint whose host or path identifies the operator's account. The saved provider record keeps the vendor ID separately from its editable connection fields.

Each preset encodes a reviewed vendor contract in [`internal/domain/vendors`](../../internal/domain/vendors/catalog.go), covering supported operations, generation dialects, request fields the vendor refuses or renames, and the upstream documentation reviewed. Presets whose vendors implement Chat Completions faithfully select the `compatible-chat` profile so they can serve strict routes, while specialized search, OCR, decision, and Cohere v2 presets pin their dedicated profiles. For a custom connection, choose a [provider profile](../use/providers.md) that matches the upstream API.

| ID | Provider | Endpoint | Profile |
| --- | --- | --- | --- |
| `typesafe-jev` | TypeSafe Jev | `https://api.typesafe.ai/v1` | `systemone` |
| `groq` | Groq | `https://api.groq.com/openai/v1` | `compatible-chat` |
| `mistral` | Mistral | `https://api.mistral.ai/v1` | |
| `openrouter` | OpenRouter | `https://openrouter.ai/api/v1` | `compatible-chat` |
| `together` | Together AI | `https://api.together.ai/v1` | |
| `tgi` | Text Generation Inference | `https://tgi.example.internal/v1` (placeholder) | |
| `vllm` | vLLM | `https://vllm.example.internal/v1` (placeholder) | |
| `deepseek` | DeepSeek | `https://api.deepseek.com` | |
| `fireworks` | Fireworks | `https://api.fireworks.ai/inference/v1` | `compatible-chat` |
| `deepinfra` | DeepInfra | `https://api.deepinfra.com/v1/openai` | |
| `huggingface` | Hugging Face | `https://router.huggingface.co/v1` | |
| `cohere` | Cohere | `https://api.cohere.ai/compatibility/v1` | |
| `cohere-native-v2` | Cohere native v2 | `https://api.cohere.ai/v2` | `cohere-v2` |
| `jina` | Jina AI | `https://api.jina.ai/v1` | |
| `elevenlabs` | ElevenLabs | `https://api.elevenlabs.io/v1` | |
| `deepgram` | Deepgram | `https://api.deepgram.com/v1` | |
| `assemblyai` | AssemblyAI | `https://api.assemblyai.com` | |
| `runway` | Runway | `https://api.dev.runwayml.com/v1` | |
| `stability` | Stability AI | `https://api.stability.ai` | |
| `recraft` | Recraft | `https://external.api.recraft.ai/v1` | |
| `bfl` | Black Forest Labs | `https://api.bfl.ai/v1` | |
| `voyage` | Voyage AI | `https://api.voyageai.com/v1` | |
| `perplexity` | Perplexity | `https://api.perplexity.ai` | `perplexity-search` |
| `tavily` | Tavily | `https://api.tavily.com` | `tavily-search` |
| `exa` | Exa | `https://api.exa.ai` | `exa-search` |
| `parallel` | Parallel | `https://api.parallel.ai/v1` | `parallel-search` |
| `brave` | Brave | `https://api.search.brave.com` | `brave-search` |
| `azure-document-intelligence` | Azure Document Intelligence | `https://your-resource.cognitiveservices.azure.com` (placeholder) | `azure-document-intelligence-ocr` |
| `xai` | xAI | `https://api.x.ai/v1` | `compatible-chat` |
| `cerebras` | Cerebras | `https://api.cerebras.ai/v1` | `compatible-chat` |
| `sambanova` | SambaNova | `https://api.sambanova.ai/v1` | `compatible-chat` |
| `nebius` | Nebius Token Factory | `https://api.tokenfactory.nebius.com/v1` | `compatible-chat` |
| `novita` | Novita AI | `https://api.novita.ai/openai/v1` | |
| `nvidia-nim` | NVIDIA NIM | `https://integrate.api.nvidia.com/v1` | |
| `featherless` | Featherless | `https://api.featherless.ai/v1` | |
| `baseten` | Baseten | `https://inference.baseten.co/v1` | |
| `moonshot` | Moonshot AI | `https://api.moonshot.ai/v1` | `compatible-chat` |
| `moonshot-cn` | Moonshot AI (China) | `https://api.moonshot.cn/v1` | `compatible-chat` |
| `dashscope` | Alibaba Cloud Model Studio | `https://dashscope-intl.aliyuncs.com/compatible-mode/v1` | `compatible-chat` |
| `dashscope-cn` | Alibaba Cloud Model Studio (China) | `https://dashscope.aliyuncs.com/compatible-mode/v1` | `compatible-chat` |
| `zai` | Z.ai | `https://api.z.ai/api/paas/v4` | |
| `zhipu` | Zhipu BigModel | `https://open.bigmodel.cn/api/paas/v4` | |
| `minimax` | MiniMax | `https://api.minimax.io/v1` | `compatible-chat` |
| `minimax-cn` | MiniMax (China) | `https://api.minimax.cn/v1` | `compatible-chat` |
| `volcengine-ark` | Volcengine Ark | `https://ark.cn-beijing.volces.com/api/v3` | `compatible-chat` |
| `byteplus-modelark` | BytePlus ModelArk | `https://ark.ap-southeast.bytepluses.com/api/v3` | `compatible-chat` |
| `scaleway` | Scaleway Generative APIs | `https://api.scaleway.ai/v1` | `compatible-chat` |
| `ovhcloud` | OVHcloud AI Endpoints | `https://oai.endpoints.kepler.ai.cloud.ovh.net/v1` | `compatible-chat` |
| `nscale` | Nscale | `https://inference.api.nscale.com/v1` | `compatible-chat` |
| `databricks` | Databricks | `https://your-workspace.cloud.databricks.com/ai-gateway/mlflow/v1` (placeholder) | |
| `snowflake-cortex` | Snowflake Cortex | `https://your-account.snowflakecomputing.com/api/v2/cortex/v1` (placeholder) | |
| `cloudflare-workers-ai` | Cloudflare Workers AI | `https://api.cloudflare.com/client/v4/accounts/your-account-id/ai/v1` (placeholder) | |
| `vercel-ai-gateway` | Vercel AI Gateway | `https://ai-gateway.vercel.sh/v1` | |
| `ollama` | Ollama | `https://ollama.example.internal/v1` (placeholder) | |
| `lmstudio` | LM Studio | `https://lmstudio.example.internal/v1` (placeholder) | |
| `llamacpp` | llama.cpp server | `https://llamacpp.example.internal/v1` (placeholder) | |
| `infinity` | Infinity | `https://infinity.example.internal` (placeholder) | |
| `docker-model-runner` | Docker Model Runner | `https://model-runner.example.internal/engines/v1` (placeholder) | |

Selecting a preset does not certify a provider or model. Review the capabilities of each enabled model before activation. For other compatible services, select **OpenAI-compatible** and enter the endpoint. The [provider egress policy](#provider-egress-policy) applies to both presets and custom endpoints. See [routing](../use/routing.md) for encrypted custom headers, defaults, model facts, credential pools, quotas, and routing policies.

## Body size caps

OLP validates the JSON, media, and inline-media caps together at startup. An inline media item must fit inside the inline total, both stay within 128 MiB, and `OLP_HTTP_MAX_MEDIA_BODY_BYTES` must not exceed half of `OLP_MEDIA_SPOOL_CAPACITY_BYTES`. Multipart admission reserves half of the spool for untrusted parsers, so a larger media cap would make every multipart request return HTTP 503. Raise `OLP_MEDIA_SPOOL_CAPACITY_BYTES` and its backing volume before raising `OLP_HTTP_MAX_MEDIA_BODY_BYTES`. Header count and size caps remain fixed.

[Multipart upload admission](../../internal/gateway/surface/resourcehttp/file_multipart.go) reserves `min(OLP_HTTP_MAX_MEDIA_BODY_BYTES, maxFileBytes * maxFiles)` from the spool budget before parsing. The parser sets a 60-second read deadline. Each endpoint also limits file sizes and counts.

| Endpoint | Per-file limit and max files | Reservation formula |
| --- | --- | --- |
| `POST /v1/images/edits` | 50 MiB, up to 33 files | `min(OLP_HTTP_MAX_MEDIA_BODY_BYTES, 50 MiB * 33)` |
| `POST /v1/images/variations` | 50 MiB, 1 file | `min(OLP_HTTP_MAX_MEDIA_BODY_BYTES, 50 MiB)` |
| `POST /v1/audio/transcriptions`, `POST /v1/audio/translations` | 25 MiB, 1 file | `min(OLP_HTTP_MAX_MEDIA_BODY_BYTES, 25 MiB)` |
| `POST /v1/videos` | 20 MiB reference, 1 file | `min(OLP_HTTP_MAX_MEDIA_BODY_BYTES, 20 MiB)` |
| `POST /v1/files`, `POST /anthropic/v1/files` | Full media body cap, 1 file | `OLP_HTTP_MAX_MEDIA_BODY_BYTES` |

`OLP_PROVIDER_MAX_RESPONSE_BYTES` and `OLP_PROVIDER_MAX_EVENT_BYTES` apply across every gateway connector kind (OpenAI, OpenAI-compatible, Anthropic, Gemini, Azure OpenAI, Azure AI Search, Vertex AI, Amazon Bedrock, Amazon SageMaker AI, IBM watsonx.ai, and plugin connectors). The response cap also bounds buffered media responses, staged file and batch payloads, retained response and interaction bodies, and streamed events aggregated for a non-streaming caller.

## Provider egress policy

The default `OLP_EGRESS_STRICT=false` permits private addresses and plain HTTP. The shared [egress policy](../../internal/platform/egress/egress.go) accepts absolute HTTP(S) endpoints without embedded credentials or fragments. Individual integrations can impose additional restrictions.

For production, set `OLP_EGRESS_STRICT=true` consistently across processes to require public HTTPS destinations by default. With this setting, OLP checks literal addresses, filters DNS answers to permitted addresses, and refuses a connection if no permitted address remains. The standard egress client checks redirect destinations in strict mode and uses environment proxy settings only when strict mode is disabled. Explicit provider proxies (`options.network.proxy_url`) reject `socks5h://` in strict mode (use `socks5://` instead), resolve targets locally, and pass resolved IP literals to HTTP CONNECT and SOCKS5 tunnels (while TLS still verifies the original hostname via SNI). Because tunnels receive IP literals rather than hostnames, proxies with hostname-based ACLs may reject strict-mode requests unless they allow the resolved IPs or match on TLS SNI.

Use narrow exceptions for trusted private services in strict mode.

- `OLP_PROVIDER_EGRESS_ALLOW_CIDRS` allows the listed IP addresses or networks, including addresses reached through DNS.
- `OLP_PROVIDER_EGRESS_ALLOW_HTTP_HOSTS` permits plain HTTP for exact hostnames or IP literals. Enter the host without a port.

For example, a private HTTPS endpoint at `10.1.2.3` needs only the address exception. A plain HTTP endpoint at the same IP needs both exceptions. They apply installation-wide, including to the [OIDC HTTP client](../../internal/platform/egress/identity.go). Account for all configured integrations before enabling strict mode.

## Operations script variables

Operations script variables are intentionally kept separate from server runtime settings. `OLP_BACKUP_*` supports `scripts/backup.sh`, `OLP_RESTORE_*` and `OLP_MAINTENANCE_BIN` support `scripts/restore.sh`, and `OLP_PSQL` and `OLP_CONFIRM_REQUEST_METADATA_STREAM_LOSS` support `scripts/record-request-metadata-stream-loss.sh`. See [`CONTRIBUTING.md`](../../CONTRIBUTING.md) and [Operations](operations.md) for command-specific requirements.

## Mounted connectors

`OLP_CONNECTOR_CONFIG_FILE` loads the `providers` list illustrated in [`deploy/connectors.example.json`](../../deploy/connectors.example.json). For each enabled provider, set `provider_id` to its UUID and copy the nested `configuration` from its published revision. The configuration must match that revision, including `profile_id`, `profile_revision`, endpoint, region, deployment, headers and network settings. This also applies to [plugin providers](../use/plugins.md#providers-from-plugin-profiles).

For static credentials, set `credential_file` to the mounted secret path. Restrict file permissions and use valid JSON for multiline credentials. Omit `credential_file` for ADC and the AWS default chain. A provider authenticating through a [grant](../use/plugins.md#grant-enrollment) cannot be mounted because its grant lives under a database credential version that requires the master key.

Without `OLP_MASTER_KEY_FILE`, each mounted connector serves the published default credential slot and enforces its slot and connection limits. Releases containing enabled named slots require the master key so each attempt can load its published credential version. Database-encrypted revisions remain authoritative whenever the master key is configured.

## Installation settings

Runtime installation policies stored in PostgreSQL are managed through `GET /api/v1/settings`, `GET /api/v1/settings/{key}`, and `PUT /api/v1/settings/{key}` (`internal/projects/settings/settings.go`). Updates require installation-wide `settings` authority (plus extra authority for authentication controls noted below) and record a `setting.update` audit event. Send `value` as a string, for example `{"value":"30"}`. To detect concurrent edits, send the current `ETag` in `If-Match`. A mismatch returns HTTP 412. Omitting the header or sending `*` skips the check. Setting updates do not replay responses by `Idempotency-Key`.

| Key | Default | Allowed values and behavior |
| --- | --- | --- |
| `retention.requests_days` | `30` | Integer from `1` to `3650`. Controls how many days OLP retains request history, ingested trace spans, agent runs, and CloudEvents metering receipts. |
| `retention.usage_days` | `90` | Integer from `1` to `3650`. Controls how many days OLP retains hourly usage rollups, batch settlement evidence, and imported provider billing totals. |
| `retention.audit_days` | `365` | Integer from `1` to `3650`. Controls how many days OLP retains management audit log entries. |
| `guardrails.stream_window_bytes` | `65536` | Integer from `256` to `1048576` (1 MiB). Sets the streaming guardrail inspection window and immediately publishes a new runtime release. Rejected if incompatible with published guardrails. |
| `health.failure_threshold` | `5` | Integer from `1` to `1000`. Counted failures within the sliding window that open a provider circuit. |
| `health.failure_window_seconds` | `30` | Integer from `1` to `3600`. Sliding window for counting failures. |
| `health.circuit_open_seconds` | `30` | Integer from `1` to `3600`. Time an open circuit waits before allowing a half-open probe. |
| `health.rate_limit_cooldown_seconds` | `10` | Integer from `1` to `3600`. Slot cooldown when a rate limit lacks a positive `Retry-After` delay. |
| `health.max_cooldown_seconds` | `60` | Integer from `1` to `3600`. Upper bound on positive `Retry-After` delays for slot cooldowns. |
| `health.credential_cooldown_seconds` | `60` | Integer from `1` to `3600`. Cooldown for a rejected credential version. |
| `budgets.time_zone` | `UTC` | Valid IANA time zone name. Schedules day, week, and month calendar boundary transitions without resetting in-progress windows. Reads include a computed `calendar` status object. |
| `limits.valkey_unavailable` | `fail_closed` | `fail_closed` or `fail_open`. `fail_closed` rejects requests when configured Valkey limits cannot be enforced, while `fail_open` lets rate-limited and concurrency-limited keys proceed without a Valkey lease during an outage. Key and group cost budgets always fail closed. See [limit enforcement](../develop/accounting.md#limits-and-budgets). |
| `auth.local_login_enabled` | `true` | `true` or `false`. Additionally requires `local_login` authority and verifies that at least one usable installation owner remains able to sign in. |
| `auth.mfa_required` | `false` | `true` or `false`. Additionally requires `access` authority. Requires enrolled local MFA factors for password sign-in. |
| `trace_url_template` | `""` | Empty string or an HTTP(S) URL template containing `{trace_id}` with no userinfo, backslashes or whitespace. Use HTTPS for production trace viewers. |

Changing a `health.*` setting publishes a new runtime generation. Provider connections inherit these defaults unless they specify [health policy overrides](../use/routing.md#health-policy-and-failover-thresholds).

Portable desired-state export, plan, and apply artifacts (`openllmproxy.dev/config/v2`) and credential bindings are documented in [Configuration promotion](automation.md#configuration-promotion).
