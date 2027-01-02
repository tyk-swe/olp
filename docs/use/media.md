# Vendor media

Reviewed media vendors serve OpenAI clients through the gateway's image, speech, transcription, and video endpoints on transformed routes: `/v1/images/generations`, `/v1/images/edits`, `/v1/audio/speech`, `/v1/audio/transcriptions`, `/v1/audio/translations`, and `/v1/videos*` (`POST /v1/videos`, `GET /v1/videos`, `GET /v1/videos/{video_id}`, `GET /v1/videos/{video_id}/content`, and `DELETE /v1/videos/{video_id}`).

Each vendor [contract](../../internal/domain/vendors/catalog.go) declares the media operations it supports. When a vendor API differs from OpenAI's media wire, its [media codec](../../internal/media/vendor.go) performs translation; other reviewed vendors speak OpenAI's media wire directly.

## Certification

Media certification avoids billable work wherever a vendor exposes a costless model listing or account probe (proving credential validity alongside the reviewed codec). Vendor media operations certify in `unary` mode except Runway's `video_create`, which certifies in `async` mode (`video_create`/`openai`/`async`).

Vertex AI, Bedrock, and Azure OpenAI offer no costless media proof, so certification sends the smallest real billable call (one low-quality image, two characters of speech, or a tenth of a second of silence to transcribe). Because vendor media codecs translate requests and responses, they serve transformed routes only (`strict` routes refuse with `native_media_contract`, and native profile media defaults do not apply).

## Vendors

| Vendor | Operations | Wire | Account probe |
| --- | --- | --- | --- |
| [xAI](https://docs.x.ai/developers/rest-api-reference/inference/images) | `image_generation` | `xai-images`, mapping sizes to aspect ratios | `GET /v1/api-key` |
| [Groq](https://console.groq.com/docs/speech-to-text) | `transcription`, `translation` | `groq-audio`, serving `json` from `verbose_json` | `GET /openai/v1/models` |
| [ElevenLabs](https://elevenlabs.io/docs/api-reference/introduction) | `speech`, `transcription` | `elevenlabs` | `GET /v1/user` |
| [Deepgram](https://developers.deepgram.com/reference/deepgram-api-overview) | `speech`, `transcription` | `deepgram` | `GET /v1/projects` |
| [AssemblyAI](https://www.assemblyai.com/docs/pre-recorded-audio/api-reference/transcripts/submit) | `transcription` | `assemblyai`, polled | `GET /v2/transcript?limit=1` |
| [Runway](https://docs.dev.runwayml.com/api) | `video_create`, `video_get`, `video_content`, `video_delete` (`video_list` served from durable jobs) | `runway`, durable video jobs | `GET /v1/organization` |
| [Stability AI](https://platform.stability.ai/docs/api-reference) | `image_generation`, `image_edit` | `stability` | `GET /v1/user/balance` |
| [Recraft](https://www.recraft.ai/docs/api-reference/endpoints) | `image_generation` | `recraft` | `GET /v1/users/me` |
| [Black Forest Labs](https://docs.bfl.ai/api_integration/integration_guidelines) | `image_generation` | `bfl`, polled | `GET /v1/credits` |
| [Gemini API](https://aistudio.google.com/docs/image-generation) | `image_generation`, `speech`, `transcription` | `gemini` | Model listing |
| [Vertex AI](https://docs.cloud.google.com/gemini/platform/models/capabilities/image-generation) | `image_generation`, `speech`, `transcription` | `gemini` | Real call |
| [Amazon Polly](https://docs.aws.amazon.com/polly/latest/dg/API_SynthesizeSpeech.html), through Bedrock | `speech` | `polly` | Real call |

### xAI

Maps `1024x1024`, `1536x1024`, `1024x1536`, `1792x1024`, `1024x1792`, and `auto` to aspect ratios (`1:1`, `3:2`, `2:3`, `16:9`, `9:16`, `auto`), returning 1 to 10 images as `url` or `b64_json` and accepting `user`. Refuses quality, style, background, moderation, output format/compression, partial images, streaming, and image edits.

### Groq

Requests `verbose_json` upstream when a caller asks for `json` so usage records carry Groq's billed duration (10-second minimum), returning text alone. Passes through `text` and `verbose_json` and refuses `srt`, `vtt`, diarized formats, streaming, `include`, chunking strategies, and known speakers.

### ElevenLabs

Authenticates via `Xi-Api-Key`. Speech takes an ElevenLabs voice ID, returns `mp3`, `opus`, `pcm`, or `wav`, accepts `speed` from 0.7 to 1.2, and meters `Character-Cost`. Transcription returns `json` or `verbose_json` (language, duration, timed words), accepts `language`, and refuses prompts, temperature, text, subtitles, and translation.

### Deepgram

Authenticates via `Authorization: Token <key>`. Aura models encode the voice in the model name (`aura-2-thalia-en` uses `thalia`), returning `mp3`, `opus`, `aac`, `flac`, `wav`, or `pcm` and metering `Dg-Char-Count`. Transcription uploads raw audio and returns `json` or `verbose_json`. Translation is declined.

### AssemblyAI

Authenticates via raw `Authorization` without a scheme prefix. Uploads audio, submits a transcript (`speech_models`), polls once per second (up to 240 steps within the attempt deadline), and deletes the upstream transcript after reading. Returns `json`, `verbose_json`, or `text`, accepts `language`, and refuses prompts, temperature, and translation. EU endpoint is `https://api.eu.assemblyai.com`.

### Runway

Tracks video tasks as durable media jobs pinned to the provider revision with `X-Runway-Version: 2024-11-06`. Maps `size` to Runway's ratio, `seconds` to duration (default 4), and `input_reference` to `image_to_video`. Content fetches the first output from Runway's CDN without credentials. No thumbnails or spritesheets are provided.

### Stability AI

Accepts `stable-image-ultra`, `stable-image-core`, or `sd3.5-*` for single-image `b64_json` (`png`, `jpeg`, `webp`) at mapped aspect ratios, and `stable-image-inpaint` for masked or alpha-channel edits. Content-filter rejections return `content_filter` and HTTP 403 `content_moderation` leaves the credential active.

### Recraft

Generates 1 to 6 raster images (`url` or `b64_json`, `png` or `webp`) at mapped aspect ratios. Vector/SVG models are refused.

### Black Forest Labs

Authenticates via `X-Key`, submits FLUX jobs, polls `polling_url` once per second (up to 240 steps, restricted to the provider host or `*.bfl.ai` passing egress), and downloads the signed `result.sample` image without credentials (10-minute expiry) as `b64_json` (`png` or `jpeg`). Moderated requests return `content_filter`; other post-submission failures stay ambiguous because BFL may still bill.

### Gemini on the Gemini API and Vertex

Serves `image_generation`, `speech`, and `transcription` via `generateContent` on `gemini` and `vertex_ai` (`adc`/`service_account`). Certified image models return one `b64_json` image, bill reported tokens, and return `content_filter` or `no_image` on refusal. Speech uses prebuilt voices (such as `Kore`) in `wav` or `pcm` at natural pace (`speed` refused). Transcription inlines `audio/*` bytes and returns `json` or `text` (refusing prompts, language hints, timestamps, chunking, known speakers, and streaming). Legacy `imagen-` prefixes route to `:predict`, though Google retired Imagen on Gemini API (2026-08-17) and Vertex AI (2026-06-30).

### Amazon Polly

Bedrock connections serve `/v1/audio/speech` through `polly.{region}` (signed for `polly`, requiring `polly:SynthesizeSpeech`). Model names the Polly engine (`standard`, `neural`, `long-form`, or `generative`), `voice` names a Polly voice ID (such as `Joanna`), output supports `mp3` and `opus`, and usage meters `x-amzn-RequestCharacters`.

### Declined media vendors

- **fal**: No costless authenticated endpoint for ordinary API keys (available via plugins or custom endpoints).
- **Google Cloud Text-to-Speech**: Covered by Gemini speech models; separate host and required voice-language field do not fit OpenAI speech.
- **Retired video vendors**: Azure Sora (2026-10-15), Gemini Veo (2026-10-22), and Amazon Nova Reel (2026-09-30) reached end of life. Vertex Veo is declined due to ambiguous non-GCS byte retrieval and no deletion endpoint (Runway serves Veo 3.1).

## Transcription output and usage

For targets supporting subtitles, OLP uses the effective `response_format`,
including a provider default. SRT returns `application/x-subrip`, VTT returns
`text/vtt` and plain text returns `text/plain`, all with UTF-8 encoding.
Verbose JSON preserves an explicitly empty `segments` array.

[Metering](../operate/pricing.md#metering) uses token usage when supplied.
Otherwise OLP reads the top-level `duration` and falls back to `usage.seconds`
when `usage.type` is `duration`. Missing duration and token counts do not
establish zero usage.

## Durable media jobs

`POST /v1/videos` records a durable media job with an OLP UUID before dispatching upstream, pinning the runtime generation, provider revision, credential slot, credential version, and route fidelity (`strict` or `transformed`). Follow-up client calls (`GET /v1/videos`, `GET /v1/videos/{video_id}`, `/content`, `DELETE`) enforce API-key ownership and route directly to the pinned upstream job with no failover.

Publishing a new route does not move an existing job. New releases index
the video route and its providers for historical lookups. Earlier releases
use the saved release document. Both paths still check the pinned credential
against current authority, so revocation can prevent a later poll or download.

On transformed routes, a detail read reports the progress and status
accepted by the job store. A late poll cannot move a completed job back to
running. The gateway checks the poll against the bound model and preserves
the provider's error code on failures. Strict reads preserve the native
object with gateway-owned identifiers.

Jobs track execution state (`queued`, `running`, `succeeded`, `failed`, `cancelled`) and reconciliation lifecycle (`creating`, `active`, `create_ambiguous`, `create_cleanup_pending`, `delete_pending`, `deleted`). A background reconciler polls up to 16 runnable jobs every 5 seconds (4 concurrent workers, exponential backoff up to 300 seconds) and retains active records until `expires_at` or 30 days.

| Operator endpoint | Behavior |
| --- | --- |
| `GET /api/v1/media-jobs` | Lists jobs newest first with cursor pagination (`limit` 1 to 200, default 50) and filters (`route`, `state`, `lifecycle`, `api_key_id`, `provider_id`, `created_after`, `created_before`). |
| `GET /api/v1/media-jobs/{job_id}` | Returns job metadata, reconciliation status, and observed `ETag`. |
| `POST /api/v1/media-jobs/{job_id}/refresh` | Runs an immediate reconciliation poll (5-minute deadline). Returns `409 media_job_busy` if claimed or `409 media_job_caller_credential` for caller-supplied credentials. |
| `GET /api/v1/media-jobs/{job_id}/content` | Streams `video`, `thumbnail`, or `spritesheet` for an active succeeded job, auditing `media_job.content_download`. The `variant` query parameter is required; a missing or unknown value returns `400 invalid_request`. Returns `409` or `503 media_content_unavailable` when unavailable. |
| `DELETE /api/v1/media-jobs/{job_id}` | Deletes stored upstream output (optional `If-Match` returns `412 etag_mismatch` if stale). Returns `204` once confirmed or `409 media_job_delete_pending` while background reconciliation finishes. |

Once a replica observes a [credential revocation](../develop/architecture.md#runtime-publication-and-authority), it refuses subsequent polls, refreshes, downloads and deletes that need that credential (`media_job_credential_revoked`). In the console, **Media jobs** (`/media-jobs` and `/media-jobs/{jobId}`) exposes metadata, timelines, **Refresh now**, **Download content**, and **Delete content** without displaying uploaded or generated media inline.
