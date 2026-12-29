# Writing a plugin

A [plugin](../use/plugins.md) is a confined WebAssembly reactor that supplies
provider authentication and hosting around one of OLP's built-in provider
dialects, a custom guardrail evaluator, or a route selector predicate. This
guide explains how to write one with the Go SDK at `github.com/tyk-swe/olp/plugin`
and documents ABI version 2 that the SDK implements. Start from the complete
reference plugin in [`plugin/reference`](../../plugin/reference/main.go).

Plugins build with the Go version in OLP's `go.mod`. During 0.x the plugin ABI
carries no compatibility promise, so build each plugin with the SDK from the OLP
version that will run it. OLP refuses a module built for another ABI version at
install.

## Import paths

Public packages live under capability-named top-level folders. Plugin authors
import only `github.com/tyk-swe/olp/plugin`, which re-exports every author-facing
type, error code and constant so plugins do not need to import the wire ABI
package (`github.com/tyk-swe/olp/plugin/abi`) directly. The generated clients
live under `github.com/tyk-swe/olp/management`,
`github.com/tyk-swe/olp/guardrails` and `github.com/tyk-swe/olp/inference`.

The management contract lives at `management/management.json`, which `make api`
combines from the fragments in `management/openapi/`. The inference contract
lives at `inference/inference.json`, and the guardrails contract at
`guardrails/guardrails.json`. Each first-party plugin program builds from a
folder next to the adapter module it serves, such as
`internal/code/auth/claude/plugin` and the folders under
`internal/code/plans`.

## A minimal plugin

A plugin is a `main` package that registers its implementation from `init` and
leaves `main` empty.

```go
package main

import "github.com/tyk-swe/olp/plugin"

type acme struct{}

func (acme) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:    "acme",
		Version: "1.0.0",
		Origins: []string{"https://api.acme.example"},
		Profiles: []plugin.Profile{{
			ID: "acme-chat", Label: "Acme Chat Completions", Dialect: "openai-chat",
			Hosting: plugin.Hosting{
				Address: "https://api.acme.example/v1",
				Headers: map[string]string{"Authorization": "Token {credential}"},
			},
		}},
	}
}

func init() { plugin.Register(acme{}) }

func main() {}
```

### Build outside the repository

Save the example as `main.go` in a new directory, or copy one of the
[templates](#templates) there. Set `OLP_SOURCE` to the absolute path of
the OLP checkout you plan to run. From the new directory, initialize a Go
module once, choosing your own module path.

```sh
go mod init example.org/gateway-plugin
go mod edit -replace "github.com/tyk-swe/olp=${OLP_SOURCE:?}"
go mod tidy
```

This local replacement uses the SDK in the selected checkout. Keep the local
path out of published modules. Build a WASI preview 1 reactor with the
checkout's Go toolchain.

```sh
GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 GOFLAGS= go build -mod=readonly -trimpath -buildvcs=false -buildmode=c-shared -o plugin.wasm .
```

A module built without `-buildmode=c-shared` is a WASI command, which OLP
refuses. In **Plugins**, open **Custom +**, choose **Upload .wasm**, select
`plugin.wasm` and choose **Install plugin**. Review the declared origins before
[approving a build](../use/plugins.md#reviewing-and-approving).

### Verify an indexed plugin

A change to a shared Go dependency can change a plugin's digest even when
its manifest and version stay the same. Run these commands from the repository
root with the [project toolchain](../../CONTRIBUTING.md).

```sh
modules=$(mktemp -d)
go run ./cmd/pluginindex check "$modules"
```

The check builds the newest release of each [indexed plugin](../use/plugins.md#reviewed-plugin-index)
and writes matching modules into the temporary directory. For a changed build,
commit the source first so `pluginindex entry` records the correct revision.
For example, inspect the Codex module with

```sh
go run ./cmd/pluginindex entry internal/code/auth/codex/plugin
```

Review the digest, size, ABI, profiles and origins. Add the reviewed release
at the front of the plugin's `releases` list, preserve earlier releases and
update `published_at`. Run `make catalog-sign` for the development signature,
review the resulting diff and rerun `make check-go`.

## Templates

Three templates in [`plugin/templates`](../../plugin/templates) cover the
authentication schemes a profile's hosting cannot express by itself. Each
template ships `main.go` and a `README.md`, imports only `github.com/tyk-swe/olp/plugin`
and builds to a module OLP can install. The templates do not ship test files,
and CI checks their Go source through `go vet` and `golangci-lint` rather than
compiling WebAssembly modules or running template tests.

| Template | Authenticates with | Uses |
| --- | --- | --- |
| [`oauth-client-credentials`](../../plugin/templates/oauth-client-credentials) | Access tokens the OAuth 2.0 client credentials grant issues, refreshed by running the grant again | A grant with a pasted secret, `Fetch` |
| [`signed-request`](../../plugin/templates/signed-request) | An HMAC signature of each request so the secret never travels | A static credential, the signing hook |
| [`token-exchange`](../../plugin/templates/token-exchange) | Bearer tokens exchanged for an API key (RFC 8693, or an IAM service's variant) | A grant with a pasted secret, `Fetch` |

Follow the template's README to adapt the upstream constants and names.
Use the [same module setup and build command](#build-outside-the-repository)
for each standalone plugin.

## The manifest

OLP calls `Manifest` once at install and stores the result with the module's
digest. It never changes for that digest, so bump `Version` and install a new
build to change it.

| Field | Rule |
| --- | --- |
| `Name` | 1 to 64 lowercase letters, digits and hyphens, starting and ending with a letter or digit. Builds sharing a name are digests of the same plugin. |
| `Version` | 1 to 64 letters, digits, `.`, `-`, `_` and `+`. |
| `Description` | Optional, at most 500 characters with no control characters. |
| `Capabilities` | Optional struct declaring non-profile hooks: `Guardrail` (implements `plugin.Guardrail`) and `RoutePredicate` (implements `plugin.RoutePredicate`). |
| `Origins` | At most 16 distinct `http` or `https` origins in canonical lowercase form without a path, credentials, query or default port, such as `https://api.acme.example` or `http://127.0.0.1:8080`. These are the only origins the plugin may ever reach once an owner approves them. |
| `Profiles` | 0 to 16 provider profiles (at least 1 profile is required unless `Capabilities.Guardrail` or `Capabilities.RoutePredicate` is true). Each profile carries an `ID` unique in the plugin (same syntax as `Name`, and never a built-in profile ID such as `openai-chat`), a `Label` of 1 to 100 characters, the `Dialect` it serves, the `Options` its providers set, its `Hosting` adaptation, optional `Signing` and optional `Grant` authentication. |

A profile serves one of OLP's built-in dialects whose requests and events are
plain HTTP JSON and server-sent events, namely `openai-chat`,
`openai-responses`, `anthropic-messages` or `gemini-generate-content`. A plugin
never defines a dialect. OLP refuses a manifest that is invalid, names another
dialect or carries fields it does not know, reporting the offending field in the
returned problem.

The Go SDK validates interface implementations when answering `manifest`. If a
plugin declares `Signing: true` without implementing `Signer`, `Grant` without
`GrantEnroller`, `Capabilities.Guardrail: true` without `Guardrail`, or
`Capabilities.RoutePredicate: true` without `RoutePredicate`, the manifest call
returns an error and OLP refuses to install the build.

### Options

A profile's `Options` declare up to 16 non-secret settings that each provider
using the profile sets, such as an account ID, a region or a project. The
console's provider wizard shows them in declared order, and OLP validates every
provider's values against them. Hosting templates place them, and `SignRequest`,
`GrantStart`, `GrantExchange`, `GrantPoll` and `GrantRefresh` carry them
directly in their `Options` map.

```go
Options: []plugin.Option{
	{Name: "account", Label: "Account", Description: "The Acme account that serves requests.", Pattern: "^[a-z0-9-]{1,40}$"},
	{Name: "region", Label: "Region", Enum: []string{"us", "eu"}},
},
```

| Field | Rule |
| --- | --- |
| `Name` | 1 to 64 lowercase letters, digits and underscores, starting with a letter and unique in the profile. Templates reference it as `{options.<name>}`. |
| `Label` | 1 to 100 characters, used as the wizard label for the field. |
| `Description` | Optional, at most 500 characters. |
| `Optional` | A provider may leave an optional option unset, so templates cannot reference it and plugin code sees it only when set. Every other option is required. |
| `Enum` | Optional, at most 64 distinct values naming the only values the option accepts. |
| `Pattern` | Optional regular expression in RE2 syntax of at most 512 characters that values must match. As in JSON Schema it matches anywhere in the value, so anchor it with `^` and `$`. An option declares an enum or a pattern, not both. |

Every value is text of 1 to 256 characters without control characters. Options
are not secret because they appear in provider configuration, revision diffs and
configuration exports, and OLP does not redact them.

### Hosting adaptation

A profile's `Hosting` declares where and how the dialect's requests reach the
upstream, how the upstream lists its models and how its failures are classified.
OLP runs it for every request of a provider using the profile, so the only
provider plugin code that runs per request is a [signing hook](#signing-hook).
Providers using the profile authenticate with a static credential or with a
[grant](#grants), which the adaptation places or the signing hook signs with.

| Field | Rule |
| --- | --- |
| `Address` | The upstream's base URL, which the dialect's paths extend, such as `https://api.acme.example/v1` receiving `/chat/completions`. Must be an `http` or `https` URL at one of the manifest's `Origins` without credentials, query or fragment. Required options may appear in its path, such as `https://api.acme.example/accounts/{options.account}/v1`, never in its origin, and each value fills its part of one path segment. A [grant](#grants) profile may instead begin it with the grant fact holding the upstream's base URL, such as `{grant.api_base}/v1`. |
| `Headers` | At most 16 request headers by name. Hop-by-hop, framing, content negotiation, tracing and `X-OLP-` headers belong to OLP, and the dialect's semantic headers such as `Anthropic-Version` or `OpenAI-Beta` belong to the provider. |
| `Query` | At most 16 query parameters of the address by name, using 1 to 128 letters, digits, `.`, `_`, `~` and `-`, other than the dialect's semantic query settings and addressing such as Gemini's `alt`. |
| `Envelope` | Optional JSON object wrapper around the dialect's bodies. See [Envelopes and rewrites](#envelopes-and-rewrites). |
| `Rewrites` | Optional list of at most 16 declared changes to the dialect's request body. See [Envelopes and rewrites](#envelopes-and-rewrites). |
| `Discovery` | Optional declaration of the upstream's [model listing](#model-discovery). |
| `Classification` | Optional list of at most 32 [failure classification](#failure-classification) rules. |
| `ForceStreaming` | Optional flag for upstreams that serve only streaming requests. See [Upstreams that serve only streams](#upstreams-that-serve-only-streams). |

Header and query values are templates of at most 2048 characters without control
characters. `{credential}` stands for the provider's static credential (such as
`Token {credential}`) or a grant's current access token, `{options.<name>}` for
the provider's value of a required option (such as `{options.region}`), and
`{grant.<name>}` for a grant fact the profile declares, with braces appearing
nowhere else. At least one value must place the credential unless the profile
signs requests, and the address never places it. OLP refuses a credential it
cannot place in a header, such as one containing a line break, before sending
anything, and redacts every value carrying the credential wherever it records
upstream text.

A profile whose adaptation changes only authorization, address and declared
headers serves strict routes whether or not it signs requests. An envelope or
any rewrite changes the dialect's bodies, and forced streaming changes how
non-streaming requests reach the upstream, so such a profile serves only
[transformed routes](../use/routing.md#route-fidelity). Strict
activation of a target using such a profile tells the route author to declare
the route transformed.

### Signing hook

An upstream that authenticates each request by a signature or a timestamped
token rather than by the key itself needs code per request. Such a profile sets
`Signing: true` and the plugin implements `plugin.Signer`, as the reference
plugin's `reference-signed-chat` profile does.

```go
func (acme) Sign(ctx context.Context, r plugin.SignRequest) (plugin.SignResult, error) {
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(r.Credential))
	mac.Write([]byte(timestamp + "\n"))
	mac.Write(r.Body)
	return plugin.SignResult{Headers: map[string]string{
		"X-Acme-Timestamp": timestamp,
		"X-Acme-Signature": hex.EncodeToString(mac.Sum(nil)),
	}}, nil
}
```

OLP calls `Sign` once per upstream request of a signing profile, never per
stream event, once the hosting adaptation has placed the request and its body is
final. That holds for gateway traffic as well as probes and certification sent
by control. `SignRequest` carries the profile's ID, the provider's `Options`,
the method, the absolute URL with its query, the headers, the body and the
static credential or grant's current access token.

`Sign` returns up to 16 headers to add, each one a profile could declare and the
request does not already carry. OLP redacts their values wherever it records
upstream text, just as it redacts the credential. If `Sign` fails, exceeds the
plugin limits or returns a header OLP refuses, the request is not sent and the
route fails over. Report a credential you cannot sign with as a `*plugin.Error`
with a code of your own such as `credential_expired`, because that makes the
attempt a credential failure and cools the credential's slot down. A plain
error, a panic or anything past the limits reports the `internal` code or none
and blames nothing on the credential. A plugin that declares a signing profile
without implementing `Signer` reports no manifest, so OLP refuses to install it.

Signing runs plugin code on every request, and its cost grows with the body
size because the body crosses the ABI as JSON, so keep `Sign` focused on
computing the signature itself.

### Envelopes and rewrites

Some upstreams speak a built-in dialect inside a JSON object of their own or
need a few request members set or removed. The reference plugin's
`reference-gemini` profile declares both.

```go
Hosting: plugin.Hosting{
	Address: "https://api.example.com/enveloped/v1beta",
	Headers: map[string]string{"Authorization": "Token {credential}"},
	Envelope: &plugin.Envelope{
		Request:  "request",
		Fields:   map[string]string{"model": "{model}"},
		Response: "response",
	},
	Rewrites: []plugin.Rewrite{
		{Op: plugin.RewriteSet, Path: "/generationConfig/candidateCount", Value: json.RawMessage(`1`)},
		{Op: plugin.RewriteDefault, Path: "/systemInstruction", Value: json.RawMessage(`{"parts":[{"text":"You are the reference assistant."}]}`)},
		{Op: plugin.RewriteDelete, Path: "/generationConfig/seed"},
	},
},
```

OLP runs both around its built-in codecs, so codecs, guardrails and usage
accounting see plain dialect bodies in this order.

1. OLP prepares the dialect's request, then applies the rewrites in order. The
   route inspector's effective request shows the result.
2. The envelope wraps what OLP sends so a Gemini request travels as
   `{"model": "...", "request": {"contents": [...], ...}}`.
3. OLP unwraps each successful response and each server-sent event, reading the
   `response` member from `{"response": {...}, "traceId": "..."}`. A response or
   event without the member, such as an upstream error or `[DONE]`, reaches the
   dialect as it is, and error responses are read as they are.

| Field | Rule |
| --- | --- |
| `Envelope.Request` | The member of the upstream's request object that carries the dialect's request body. Without it, OLP sends the body as it is. |
| `Envelope.Fields` | Only valid with `Request`. Declares at most 16 other members of the request object by name, other than `Request`. Values are templates that become JSON strings, where `{model}` stands for the upstream model and `{options.<name>}` stands for a required option. The credential never goes in a body. |
| `Envelope.Response` | The member of each successful response and stream event that carries the dialect's response or event. Without it, OLP reads responses as they are. |
| `Rewrites[].Op` | `set` replaces the member, `default` sets it unless the request has it (even as `null`), and `delete` removes it if present. |
| `Rewrites[].Path` | A JSON pointer to an object member, 1 to 8 names deep, such as `/generationConfig/seed`. Each member is rewritten at most once, and nothing inside a member another rewrite changes. The model and delivery members OLP binds (`/model`, `/stream` and Chat Completions' `/stream_options`) cannot be rewritten. |
| `Rewrites[].Value` | The JSON value to set or default to, which may be `null`. `delete` takes none. |

Member names in envelopes and paths are 1 to 128 letters, digits, `_`, `-` and
`.`. Setting or defaulting a member creates the objects above it, and if one of
them is present but not an object, OLP refuses the request with an
`unsupported_parameter` error on `provider_profile` instead of sending it.
Rewrites cannot introduce provider state or replace an authorized stateful
reference. They may disable storage, yet they cannot enable it, remove or null a
Responses `store: false`, enable background work, or introduce a conversation or
a different previous response. Rewritten Responses input must contain full
inline items and file data or URLs, because account-scoped item and file
references remain unsupported.

### Model discovery

With `Discovery`, operators discover a provider's models as they do for built-in
kinds. Without it, they declare each model and OLP certifies it. OLP sends `GET`
to the listing with the profile's headers and query parameters placed as for any
request, and reads a JSON object.

| Field | Rule |
| --- | --- |
| `Path` | The listing's path extending the address, such as `/models` under `https://api.acme.example/v1`. At most 512 characters of path segments of letters, digits and URL punctuation without dot segments, query, fragment or placeholders. |
| `Models` | The listing's top-level field holding the array of model objects, such as `data`. |
| `ID` | The field of each model object holding its ID, such as `id`. OLP removes a `models/` prefix and skips objects without a valid string ID. |
| `Pagination` | Optional. `Parameter` is the query parameter carrying a cursor, such as `page_token`, other than one `Query` places. `Cursor` is the page's field holding the next page's cursor, and `More`, if declared, is its boolean field reporting whether another page follows. |

Field names are top-level names of 1 to 128 characters without control
characters. A page without a cursor is the last. With `More`, a page whose
`More` is not `true` is also the last, and one whose `More` is `true` must carry
a cursor. OLP lists at most 2000 models and refuses a listing that repeats a
cursor.

### Failure classification

`Classification` decides the class of the upstream failures its rules match,
which governs [failover and cooldown](../use/routing.md). A failure is
an unsuccessful response with the error its body states, or an error the
upstream states in-band such as a stream's error event. The stated error is the
dialect's error object, such as `{"error": {"type": "...", "code": "..."}}`.

A `FailureRule` matches a failure when every value it declares matches exactly,
and it must declare at least one of `Status` (an HTTP status from 400 to 599),
`Code` or `Type` (the stated error's code and type, at most 256 characters). A
rule with a status never matches an in-band error. The first matching rule
decides the `Class`.

| Class | Effect |
| --- | --- |
| `credential` | The upstream refused the credential, so the credential version cools down and the request fails over. |
| `rate_limited` | The upstream is limiting the credential, such as an exhausted quota, so the slot cools down (for the upstream's `Retry-After` when sent) and the request fails over. |
| `retryable` | Another attempt may succeed, so the request fails over unless the upstream may have performed work a strict route must not repeat. |
| `terminal` | The request itself was refused, so it does not fail over and the caller receives the upstream's rejection. |
| `content_filter` | The upstream's content filter refused the request, so it does not fail over within the route, may start a route's `content_filter` [fallback](../use/routing.md#fallbacks) and never counts against provider health. |

OLP's built-in rules classify every failure no rule matches, treating 401 and
403 as credential failures, 429 as a rate limit, 5xx as retryable and other 4xx
statuses as terminal. For example, an upstream that reports an exhausted quota
as a `400` with its own code declares the rule below.

```go
Classification: []plugin.FailureRule{{Status: 400, Code: "quota_exhausted", Class: plugin.ClassRateLimited}},
```

### Upstreams that serve only streams

`Hosting.ForceStreaming: true` supports `openai-responses` only. The inspector
shows the prepared `stream:true`. Streaming callers relay normally, while unary
callers aggregate the validated terminal response plus ordered
`response.output_item.done` items when the terminal omits them.

Incomplete streams yield no partial unary result, and observed consumption
remains accounted or uncertain without failover after acceptance. Aggregation is
bounded by `OLP_PROVIDER_MAX_RESPONSE_BYTES` and 4096 completed items, and
overflow returns `502 upstream_response_too_large`. Callers can request
streaming instead. See the reference plugin's `reference-streaming` profile.

## Grants

Grant profiles authenticate through `GrantEnroller` plus optional `GrantPoller`
(for device flows) and `GrantRefresher` rather than pasted static credential
versions.

```go
plugin.Profile{
	ID: "acme-account", Label: "Acme with sign-in", Dialect: "openai-chat",
	Grant: &plugin.GrantAuthentication{Facts: []string{"account"}},
	Hosting: plugin.Hosting{
		Address: "https://api.acme.example/v1",
		Headers: map[string]string{"Authorization": "Bearer {credential}", "Acme-Account": "{grant.account}"},
	},
}
```

Declare up to 16 non-secret facts of 1 to 64 lowercase letters, digits and
underscores starting with a letter. Headers and query parameters may use
`{grant.<name>}` for declared facts only, while provider-level envelopes cannot.
One address-leading fact may hold the base URL without userinfo, query or
fragment at a canonical approved origin.

```go
Grant: &plugin.GrantAuthentication{Facts: []string{"account", "api_base"}},
Hosting: plugin.Hosting{Address: "{grant.api_base}/v1", Headers: headers},
```

Every dispatch rechecks origin, network and egress. For masked pasted-key
enrollment, set `Input: plugin.GrantInputSecret` and return the key-page URL
from `StartGrant`. This input mode cannot use a device flow. The coding-plan
plugins return the key as `AccessToken` with no expiry or refresh and use a
profile-scoped stable key fingerprint as `Principal`. The [token exchange
template](../../plugin/templates/token-exchange) instead exchanges the key
for a short-lived access token.

```go
func (acme) StartGrant(ctx context.Context, start plugin.GrantStart) (plugin.GrantAuthorization, error)
func (acme) ExchangeGrant(ctx context.Context, exchange plugin.GrantExchange) (plugin.Grant, error)
func (acme) PollGrant(ctx context.Context, poll plugin.GrantPoll) (plugin.Grant, error)
func (acme) RefreshGrant(ctx context.Context, refresh plugin.GrantRefresh) (plugin.Grant, error)
```

`StartGrant` returns either an authorization `URL` or a `Device` challenge.
The URL or device verification URL must use an approved origin. OLP encrypts
the plugin’s `Session` (up to 16 KiB) for use during enrollment. Each grant
request carries the provider’s option values in `Options`.

- For URL enrollment, the operator has 10 minutes to submit up to 8 KiB
  of input. OLP consumes the session once for `ExchangeGrant`. For a PKCE
  flow, check the callback state and return `plugin.CodeStateMismatch` on
  mismatch.
- For device enrollment, return a user code of 1 to 64 bytes and a positive
  lifetime in seconds. OLP caps the lifetime at 30 minutes. Implement
  `PollGrant` to check progress. The polling interval defaults to 5 seconds,
  increases by 5 seconds on `slow_down` and cannot exceed 300 seconds.

A completed grant needs a header-safe `AccessToken` of at most 16 KiB, a
stable account `Principal` of 1 to 256 bytes and every declared fact (up to
2,048 bytes each). The optional `RefreshToken` also has a 16 KiB limit.
`ExpiresIn` is in seconds, up to ten years.

Principal stability determines rotation versus a changed serving identity.
Grants belong to an exact installed digest and profile, so changing either
requires re-enrollment. `RefreshGrant` receives the current refresh token,
facts and options, returns a new access token, expiry and optional replacement
refresh token (leaving it empty preserves the current one), and may report
matching principal and facts. A permanently unusable token returns
`plugin.CodeInvalidGrant`. Only provably undispatched failures can retry, while
ambiguous dispatch lapses without token replay. Exact retained pins can keep an
old revision's grant refreshable.

Return operator-visible errors as `*plugin.Error`, because other errors become
`internal`. Never log tokens or derived secrets despite host redaction. The
fictional reference plugin demonstrates PKCE, rotating refresh and base-URL
facts, while production upstream use requires independent permission and
evidence. See [grant lifecycle](../use/plugins.md#grant-refresh).

## Guardrails

A plugin can evaluate guardrail segments by setting `Capabilities: plugin.Capabilities{Guardrail: true}`
in its manifest and implementing `plugin.Guardrail`.

```go
func (myPlugin) EvaluateGuardrail(ctx context.Context, req plugin.GuardrailRequest) (plugin.GuardrailVerdict, error) {
	return plugin.GuardrailVerdict{Action: "pass"}, nil
}
```

Guardrail calls receive no HTTP capability, suppress diagnostic logs so
inspected content does not leak, and run within the standard plugin memory and
time limits.

## Route predicates

A plugin can decide a route
[selector](../use/routing.md#request-selectors) by setting
`Capabilities: plugin.Capabilities{RoutePredicate: true}` in its manifest and
implementing `plugin.RoutePredicate`. OLP calls it while planning a request on a
route whose selector names the plugin by digest, passing the features computed
during admission and never the request's content. Those features cover the
operation, estimated input and requested output tokens, streaming, tool
presence, input modalities, structured output and reasoning effort. Attribution
labels never take part.

```go
func (myPlugin) MatchRoute(ctx context.Context, f plugin.RouteFeatures) (plugin.RouteVerdict, error) {
	return plugin.RouteVerdict{Match: f.Tools && f.InputTokens > 8000}, nil
}
```

A match can only narrow the route's targets or delegate to a route the key may
use. OLP grants route predicates no capability other than logging and bounds
each call to 250 milliseconds. An error or timeout falls through to the route's
next selector.

## What a plugin can reach

Confined calls receive a clock, cryptographic randomness and logging, while only
grant enrollment steps and refresh receive `plugin.Fetch` to approved origins.
There is no filesystem, environment, command-line argument list or arbitrary
network access. [Runtime bounds](../use/plugins.md#confinement-and-limits)
include 64 MiB linear memory, 8 MiB stack, four concurrent instances and
10-second calls, with sleep and HTTP wait consuming that budget. Package state
may persist between calls on an instance but must not be required because failed
instances are discarded.

## Logging

`plugin.Log` is a `slog` logger whose values serialize as text and whose groups
serialize as dotted keys. Standard output and standard error also log through a
per-call 16 KiB budget (64 bytes of overhead per record and 2 KiB per message or
attribute). OLP redacts supplied secrets, though plugins must still avoid
logging tokens or content or deriving unredactable secret representations.

## Testing

The SDK builds natively too, so ordinary Go tests can call a plugin's methods
directly. Outside OLP, `plugin.Log` discards its records and `plugin.Fetch`
fails as unavailable. Build the module for `wasip1` in your tests to verify that
it compiles as a reactor.

## ABI reference

The ABI is defined in package [`plugin/abi`](../../plugin/abi/abi.go), which OLP
and the SDK share. The SDK implements all of it, and this section is for authors
of other SDKs. Every plugin exchanges its [messages](#messages) through a
WebAssembly [module](#module)'s exports.

### Module

A plugin is a WebAssembly module targeting WASI preview 1 as a reactor. OLP runs
its `_initialize` export, if present, when it instantiates the module, and
refuses a module that exports `_start`.

The module exports the functions below.

| Export | Signature | Purpose |
| --- | --- | --- |
| `memory` | memory | Linear memory where every message is exchanged. |
| `olp_abi_version` | `() -> i32` | Returns the ABI version the module targets. This document describes version 2. |
| `olp_alloc` | `(size i32) -> i32` | Returns a buffer of `size` bytes for OLP to write a message into. The buffer belongs to the plugin again once OLP passes it to `olp_call` or returns it from `host_call`. |
| `olp_call` | `(ptr i32, len i32) -> i64` | Serves one request and returns its packed response, which must stay valid until the next export call. |

The module may import only the functions below.

| Import | Signature | Purpose |
| --- | --- | --- |
| `wasi_snapshot_preview1.*` | WASI | Clock, randomness and standard output and error, which OLP logs. There are no files, arguments or environment variables. |
| `olp.host_call` | `(ptr i32, len i32) -> i64` | Uses one OLP capability and returns its packed response in a buffer OLP obtained from `olp_alloc`. |

A module importing any other `olp` function is refused as built for another ABI
version, and one importing anything else is refused as invalid. Packed results
carry the buffer's pointer in the high 32 bits and its length in the low 32.

### Messages

Every message is one JSON document. What a plugin returns or sends OLP is at
most 1 MiB, while OLP's requests are as large as they must be, such as a `sign`
request carrying the body it signs. A request names a method and carries its
parameters.

```json
{"method": "manifest", "params": null}
```

A successful response wraps the result in one JSON document.

```json
{"result": {"name": "acme", "version": "1.0.0", "origins": ["https://api.acme.example"], "profiles": [{"id": "acme-chat", "label": "Acme Chat Completions", "dialect": "openai-chat", "hosting": {"address": "https://api.acme.example/v1", "headers": {"Authorization": "Token {credential}"}}}]}}
```

A failed call returns an error in place of the result.

```json
{"error": {"code": "unknown_method", "message": "The plugin does not implement sign."}}
```

Error codes `invalid_request`, `unknown_method`, `internal`, `state_mismatch`,
`origin_not_approved`, `http_failed` and `invalid_grant` are shared, along with
RFC 8628's `authorization_pending`, `slow_down`, `access_denied` and
`expired_token` for `grant_poll`. A plugin may also report codes of its own.

### Methods

OLP calls the methods below through `olp_call`.

| Method | Parameters | Result |
| --- | --- | --- |
| `manifest` | none | The manifest described above |
| `sign` | `{"profile": "...", "options": {"account": "..."}, "method": "POST", "url": "...", "header": {"Name": ["value"]}, "body": "<base64>", "credential": "..."}` | `{"headers": {"Name": "value"}}` |
| `grant_start` | `{"profile": "...", "options": {"account": "..."}}` | `{"url": "...", "session": "..."}`, or `{"device": {"verification_url": "...", "user_code": "...", "expires_in": 900, "interval": 5}, "session": "..."}` |
| `grant_exchange` | `{"profile": "...", "options": {"account": "..."}, "session": "...", "input": "..."}` | `{"access_token": "...", "refresh_token": "...", "expires_in": 3600, "principal": "...", "facts": {"name": "value"}}` |
| `grant_poll` | `{"profile": "...", "options": {"account": "..."}, "session": "..."}` | Same as `grant_exchange` |
| `grant_refresh` | `{"profile": "...", "options": {"account": "..."}, "refresh_token": "...", "facts": {"name": "value"}}` | `{"access_token": "...", "refresh_token": "...", "expires_in": 3600}`, optionally with `principal` and `facts` |
| `route_predicate` | `{"route": "...", "selector": "...", "operation": "generation", "input_tokens": 1200, "output_tokens": 256, "streaming": true, "tools": true, "modalities": ["text", "image"], "structured_output": false, "reasoning_effort": "high"}` | `{"match": true}` |
| `guardrail` | `{"guardrail": "...", "phase": "input", "request_id": "...", "route": "...", "segments": [{"id": "s1", "role": "user", "text": "..."}]}` | `{"action": "pass"}` or `{"action": "redact", "categories": ["..."], "redactions": [{"segment": "s1", "start": 0, "end": 4, "replacement": "..."}]}` |

OLP calls `sign` only for profiles that declare `"signing": true`. It calls the
grant steps only for profiles that declare `"grant"`, calling `grant_exchange`
after a `grant_start` that returned a `url` and `grant_poll` once per interval
after one that returned a `device` until it returns a grant or fails with a code
other than `authorization_pending` or `slow_down`. OLP calls `route_predicate`
only on an approved plugin whose manifest declares `"capabilities": {"route_predicate": true}`,
and calls `guardrail` only on an approved plugin whose manifest declares
`"capabilities": {"guardrail": true}`.

### Capabilities

A plugin calls the capabilities below through `host_call`.

| Capability | Parameters | Result |
| --- | --- | --- |
| `log` | `{"level": "debug" \| "info" \| "warn" \| "error", "message": "...", "attrs": {"key": "value"}}` | none |
| `http` | `{"method": "POST", "url": "...", "header": {"Name": ["value"]}, "body": "<base64>"}` | `{"status": 200, "header": {"Name": ["value"]}, "body": "<base64>"}` |

A call may use only the capabilities OLP grants it, and any other capability
returns `unknown_method`. OLP grants `http` to `grant_start`, `grant_exchange`,
`grant_poll` and `grant_refresh`.
