# Getting Started

This guide installs OpenLLMProxy with Docker Compose, creates the first owner,
connects and activates a provider, publishes a route and makes a request through
that route. Development setup follows a different path and is covered in
[Contributing](../CONTRIBUTING.md#local-development).

You need Docker with Compose and either an upstream provider account or a
reachable self-hosted model endpoint. Run the commands from the repository root.
By the end of the guide, an API key should be able to call the published route,
and the console should show the resulting records under **Requests** and
**Usage**.

## Install OLP

Build and start a fresh installation from this checkout. If you have an
existing database volume, check the [upgrade procedure](operate/operations.md#installation-and-versions)
before starting a new image.

```sh
docker compose -f deploy/compose.yaml -f deploy/compose.build.yaml up --build -d
```

The first start generates the master-key ring, the authentication HMAC key, the
database password and a one-time setup token into the `olp-secrets` and
`olp-database-secret` volumes. Later starts reuse them, so back these volumes up
with the database. The console and setup API work before the gateway has a
runtime generation. Docker may report `olp` as unhealthy during setup. Start
without `--wait` so you can activate a provider and publish the first generation.

The default public origin is `http://localhost:8080`. To use another port or
address, copy `.env.example` to `.env`, set `OLP_HOST_PORT` or
`OLP_PUBLIC_ORIGIN`, and add `--env-file .env` to every Compose command.

The build overlay uses `openllmproxy:dev` for secret initialization, migration
and serving. To use a published image, omit `-f deploy/compose.build.yaml` and
`--build`. Set `OLP_IMAGE` to the chosen release if it differs from the
[Compose default](../deploy/compose.yaml). The rest of this guide assumes the
build from this checkout.

This local installation is the quickstart path and not the complete production
topology. [Deployment](operate/deployment.md) covers production TLS, secrets,
database roles, private observability and separate process modes. The
[Configuration](operate/configuration.md) guide lists every supported variable.

## Create the first owner

Print the setup link and token.

```sh
docker compose -f deploy/compose.yaml exec olp olp setup-token
```

Open the printed link, enter the owner's display name, work email and password,
confirm the password, paste the token and choose **Create owner account**.
The console opens **Overview** with a setup checklist. The token stops working
once the owner exists. If the link is unavailable, check the setup API at the
configured origin.

```sh
curl --fail-with-body http://localhost:8080/api/v1/setup/status
```

Before setup on a fresh Compose install, both `setup_required` and
`bootstrap_token_configured` should be true. Once `setup_required` is false,
sign in with the existing owner.

## Connect and activate a provider

For the example request below, use a model that supports OpenAI Responses or
Chat Completions. For a self-hosted endpoint, check
[provider egress](operate/configuration.md#provider-egress-policy) before
testing. A loopback address inside the container points to the container itself.

1. Choose **Connect a provider** on **Overview** or **Add provider** in
   **Providers**. Select the provider, name the connection and enter the
   endpoint and credentials as prompted.
2. Open **Advanced settings** to review the API profile where available.
   Leave **Project** set to **Installation-wide** for this example. For
   project isolation, create a project first and use it for the provider,
   route and key.
3. Choose **Connect & discover models**. If the provider requires a model
   identifier up front, enter it and choose **Save & continue**.
4. Select the model to serve. If it is missing, expand **Add models manually**,
   enter the exact upstream identifier and choose **Add models**. Check the
   selection and choose **Activate provider**.

Wait for **Provider activated**. The gateway needs time to load the published
generation and Docker may take another health check to report it as healthy.
[Routing](use/routing.md#connect-and-qualify-models)
explains the full lifecycle. [Providers](use/providers.md)
covers profiles, authentication and network choices, and
[Compatibility](use/compatibility.md) states the supported surfaces.

## Publish a route

1. Choose **Create a route** after activation. If you have left the wizard,
   open **Models** and choose **Create route** beside the enabled model.
2. Set **Model slug** to `assistant`, match the provider's project and
   select the enabled **Provider model** under **Targets**.
3. Expand **Protocol, fidelity & tool execution**. For the Responses request
   below, leave **Fidelity mode** on **Strict** for a native Responses
   profile or choose **Transformed** for a Chat Completions profile.
4. Choose **Save & publish**. Check that `assistant` appears in **Routes**.

Clients use the route slug as the model name. Strict fidelity is the default
because it preserves the target provider's native contract. Choose transformed
fidelity only when the route must translate between dialects, redact content or
use a non-strict profile. The declared capabilities on the
route determine which requests it can accept.
[Route fidelity](use/routing.md#route-fidelity) explains the choice in
more detail.

## Create an API key

In **API keys**, choose **New API key**, enter a name and match the route's
project scope. Under **Allowed routes**, check `assistant`. Leaving both the
route and route group lists empty allows all current and future routes in
scope. **Advanced access & limits** defaults to **Inference requests**
(`inference`). Add **Model listing** (`models_read`) only if the client
needs discovery.

Choose **Create and show key** and save the secret before closing the dialog.
For the examples, load it into your shell as `OLP_API_KEY`. In Bash, you can
paste it at a hidden prompt without recording it in command history.

```sh
read -rs -p 'OLP API key: ' OLP_API_KEY
printf '\n'
export OLP_API_KEY
```

[Access](use/access.md) covers key expiry, rotation, network restrictions and
budget controls.

## Make the first request

With the default Compose origin, send a minimal Responses request.

```sh
curl --fail-with-body http://localhost:8080/v1/responses \
  -H "Authorization: Bearer $OLP_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"assistant","input":"Hello"}'
```

The same route can be called from JavaScript with the `openai` package installed
in the client application. See the [Python, JavaScript and Go examples](use/clients.md#official-sdks) for other clients.

```javascript
import OpenAI from 'openai';

const client = new OpenAI({
  apiKey: process.env.OLP_API_KEY,
  baseURL: 'http://localhost:8080/v1'
});
const response = await client.responses.create({
  model: 'assistant',
  input: 'Hello'
});
console.log(response.output_text);
```

A successful response has `model` set to `assistant`, `status` set to
`completed` and an assistant message under `output`. Open **Overview** and
choose **Refresh** after the worker ingests the request. Under
**Recent requests**, select `assistant` to see the attempt. **Usage** opens
the same time range. Without a matching price, the request can succeed and appear as
[unpriced](operate/pricing.md#completeness-and-unpriced-attempts).

## Connect another client

An Anthropic client uses `/anthropic` under the public origin. A Gemini client
uses `/gemini`. On a transformed Chat Completions route, changing the base URL
alone can still leave a client with no eligible target. The model needs
a capability for the client's surface and mode.

In **Models**, review the operation, surface and mode listed for the model.
If a capability is missing, use the [provider management API](use/routing.md#provider-lifecycle)
to update the model with `"enabled": true` and the full set of supported
`capabilities`, including any existing ones you need to keep. Include both
unary and streaming modes if the client uses both. Activate the updated
provider through the API or choose **Save & apply** in its **Settings** tab.

[Bedrock SDK ingress](use/providers.md#bedrock-sdk-ingress) uses `/bedrock`
and its own authentication contract. See [Clients](use/clients.md) for other
SDKs, frameworks and coding clients, or [generate a client configuration](operate/automation.md#configure-qualified-clients)
from a mounted key.
