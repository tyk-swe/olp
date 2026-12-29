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
docker compose -f deploy/compose.yaml -f deploy/compose.build.yaml up --build -d --wait
```

The first start generates the master-key ring, the authentication HMAC key, the
plugin proxy token, database password, `pgpass` and a one-time setup token
into the `olp-secrets` and `olp-database-secret` volumes. Later starts reuse
them, so back these volumes up with the database. The console and setup API work before the gateway has a
runtime generation. Compose checks process liveness, so `--wait` works during
setup. Run `docker compose -f deploy/compose.yaml exec olp olp health-probe`
to check inference readiness separately after activation.

The default public origin is `http://localhost:8080`. To use another port or
address, copy `.env.example` to `.env` and add `--env-file .env` to every
Compose command. `OLP_HOST_PORT` sets the published port. If you set
`OLP_PUBLIC_ORIGIN`, include the port in the browser origin when needed.

The build overlay uses `openllmproxy:dev` for secret initialization, migration,
the plugin Docker proxy and serving, and builds `runner-image` from
`deploy/Dockerfile.runner`. To use a published image, omit `-f deploy/compose.build.yaml` and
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

Open the printed link, enter the owner's display name, work email and a password
of 12 to 1,024 characters. **Installation name** defaults to `OpenLLMProxy`.
Confirm the password, paste the token and choose **Create owner account**.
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
   enter the exact upstream identifier and choose **Add models**. For the fastest
   setup, select only that model, set **Model slug** to `assistant` and choose
   **Activate & publish**. This creates a route in the provider's scope.
   Selecting two or more models switches the wizard to bulk route publishing
   (**Activate & publish N routes**), where you can choose a slug format, review
   slugs and set conflict handling. To customize routing first, choose
   **Activate provider** instead.

Wait for **Provider activated**. If publication fails, the provider stays
active. Check the slug and retry publication. The gateway needs time to
load the published generation.
[Routing](use/routing.md#connect-and-qualify-models)
explains the full lifecycle. [Providers](use/providers.md)
covers profiles, authentication and network choices, and
[Compatibility](use/compatibility.md) states the supported surfaces.

## Publish a route

If you used **Activate & publish**, check that `assistant` appears in
**Routes** and [create a key](#create-an-api-key). For a custom route,
follow these steps.

1. Choose **Create a route** after activation. If you have left the wizard,
   open **Models** and choose **Create route** beside the enabled model.
2. Set **Model slug** to `assistant`, match the provider's project and
   select the enabled **Provider model** under **Targets**. Use **Find provider
   models** to search by provider, display name or upstream model. Selections
   stay in the editor when you change pages.
3. Under **Protocol, fidelity & tool execution**, leave **Fidelity mode**
   on **Transformed** for automatic translation of compatible requests.
   Choose **Strict** to require native execution.
4. Choose **Save & publish**. Check that `assistant` appears in **Routes**.

Clients use the route slug as the model name. The model's declared capabilities
determine which client surfaces and modes the route accepts.
[Route fidelity](use/routing.md#route-fidelity) explains the choice in
more detail.

## Create an API key

In **API keys**, choose **New API key**, enter a name and match the route's
project scope. Under **Allowed routes**, leave **Selected routes and groups**
selected. Search for `assistant` in **Routes** and select it from the results.
**All routes in scope** grants access to current and future routes in that scope.

Expand **Access & Identity** to review the default scopes, **Inference requests**
(`inference`) and **Model listing** (`models_read`). Clear **Model listing** if
the client should only call known routes.

Choose **Create and show key** and save the secret before closing the dialog.
If a compatible example is available, **Run connection test** sends a real
request with the new key. **Copy snippet** in this dialog includes the secret.
For a shareable example with a placeholder, use **Quickstart** on **Overview**.

For the examples below, load the secret into your shell as `OLP_API_KEY`. In Bash, you can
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

### If the first call fails

- For a 401 or 403, check the key's **Inference requests** scope, project
  and grant for `assistant`. Use the API key secret from the creation dialog.
- If the gateway is still unready, open **Health** and compare the desired
  and installed generations. Check the [credential reference](operate/external-secrets.md#pinned-provider-references)
  if a new generation is waiting for a secret.
- For a ready gateway with no eligible target, use the [routing explanation](use/routing.md#explain-and-observe)
  to check the requested protocol and mode. A preview does not contact the provider.

## Connect another client

An Anthropic client uses `/anthropic` under the public origin. A Gemini client
uses `/gemini`. On a transformed Chat Completions route, changing the base URL
alone can still leave a client with no eligible target. The model needs
a capability for the client's surface and mode.

In **Models**, choose **Edit capabilities** for the provider model.
Select the supported operation, client surface and mode combinations. Include
both unary and streaming if the client uses both. Choose **Save capabilities**.
If the provider already has pending changes, review them and choose
**Save & apply** in its **Settings** tab.

[Bedrock SDK ingress](use/providers.md#bedrock-sdk-ingress) uses `/bedrock`
and its own authentication contract. See [Clients](use/clients.md) for other
SDKs, frameworks and coding clients, or [generate a client configuration](operate/automation.md#configure-qualified-clients)
from a mounted key.
