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

Open the printed link, paste the token and choose **Create owner account**.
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

1. Choose **Connect a provider** on **Overview** or **Add provider** in
   **Providers**. Select the vendor, API profile,
   endpoint and authentication method. Leave **Project** set to
   **Installation-wide** for this quickstart so **Compare models and create
   routes** can target the connection directly. If you prefer project
   isolation, create a project first and assign the connection to that project
   instead.
2. Choose **Save and test connection**. Run **Discover upstream models** or
   enter the exact upstream model identifiers, then enable the models this
   installation should serve. Some providers require an explicit probe model.
3. Certify the operation, protocol surface and mode that the route will serve
   by choosing **Validate N selected models** for bulk certification or
   **Server-certify capabilities** on an individual model. Certification can
   make a small billable upstream request.
4. Choose **Continue to activation**, review the draft, choose
   **Test completed draft**, and then choose
   **Activate provider**. Discovery and model selection alone do not publish a
   provider connection. Allow time for the gateway to load the published
   generation and for Docker to repeat its health check.

For the example request below, certify unary generation with an OpenAI
Responses profile or use a compatible Chat Completions profile and select
**Transformed** when publishing the route. For a self-hosted endpoint, check
[provider egress](operate/configuration.md#provider-egress-policy) before
testing. A loopback address inside the container points to the container itself.
[Routing](use/routing.md#connect-and-qualify-models)
explains the full lifecycle. [Providers](use/providers.md)
covers profiles, authentication and network choices, and
[Compatibility](use/compatibility.md) states the supported surfaces.

## Publish a route

For the **Installation-wide** provider connected above, publish a route through
the model comparison tool.

1. In **Models**, open **Compare models and create routes**.
2. Select the certified model and set the route name to `assistant`. Leave
   **Route fidelity** on **Strict** for native Responses or choose
   **Transformed** for the Chat Completions target.
3. Choose **Create reviewed route drafts**, review the generated draft, and
   choose **Validate and publish reviewed routes**.

**Compare models and create routes** always creates installation-wide route
drafts, which fail with `422 target_project_mismatch` if the target provider
connection belongs to a project. If you placed the provider connection in a
project, or if you want to create one route right after activation via
**Build default route**, open **Routes** and choose **New route draft**
(`/routes/new`, titled **New route**). Select the same project as the provider
connection, set the slug to `assistant`, add the certified model target, create
the draft, validate it and activate it.

Clients use the route slug as the model name. Strict fidelity is the default
because it preserves the target provider's native contract. Choose transformed
fidelity only when the route must translate between dialects, redact content or
use a non-strict profile. The certified capabilities on the
route determine which requests it can accept.
[Route fidelity](use/routing.md#route-fidelity) explains the choice in
more detail.

## Create an API key

In **API keys**, choose **New API key**, enter a name and match the route's
project scope. Keep **Inference requests** (`inference`) selected. Under
**Routes**, check `assistant`. Leaving both the route and route group lists
empty allows all current and future routes in scope. Add **Model listing**
(`models_read`) only if the client needs discovery.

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
  -d '{"model":"assistant","input":"Hello","store":false}'
```

The same route can be called from JavaScript with the `openai` package installed
in the client application.

```javascript
import OpenAI from 'openai';

const client = new OpenAI({
  apiKey: process.env.OLP_API_KEY,
  baseURL: 'http://localhost:8080/v1'
});
const response = await client.responses.create({
  model: 'assistant',
  input: 'Hello',
  store: false
});
console.log(response.output_text);
```

A successful response has `model` set to `assistant`, `status` set to
`completed` and an assistant message under `output`. Open **Overview** and
choose **Refresh** after the worker ingests the request. Under **Recent
requests**, select `assistant` to see the attempt. **Usage** opens the same
time range. Without a matching price, the request can succeed and appear as
[unpriced](operate/pricing.md#completeness-and-unpriced-attempts).

## Connect another client

An Anthropic client uses `/anthropic` under the public origin. A Gemini client
uses `/gemini`. On a transformed Chat Completions route, changing the base URL
alone can still leave a client with no eligible target. The model needs
certification for the client's surface and mode.

Open the provider's **Models** tab. Choose **Add capability**, select
**Generation**, the client surface and **Unary** or **Streaming**. Add both
modes if the client needs them. Choose **Save capability review**, then
**Server-certify capabilities**. Check the results, return to the provider's
**Settings** tab and choose **Test completed draft** and **Activate changes**.

[Bedrock SDK ingress](use/providers.md#bedrock-sdk-ingress) uses `/bedrock`
and its own authentication contract. See [Clients](use/clients.md) for other
SDKs, frameworks and coding clients, or [generate a client configuration](operate/automation.md#configure-qualified-clients)
from a mounted key.
