# OpenLLMProxy

OpenLLMProxy, or OLP, is a self-hosted AI gateway and control plane. It lets a
team connect model providers, declare or certify model capabilities,
publish stable route names and manage access, budgets and attempt-level
accounting from one installation.

The gateway serves OpenAI, Anthropic, Gemini and Bedrock client interfaces
alongside governed agent and MCP tool workflows, cloud retrieval bindings,
guardrails and subscription-backed code mode for coding clients. Its persisted
request history and telemetry are content-free by default. Provider-retained
resources, response caching and optional external capture each have a separate
and explicit storage contract.

## Run locally

From the repository root, build this checkout and start OLP, PostgreSQL and
Valkey with Docker Compose.

```sh
docker compose -f deploy/compose.yaml -f deploy/compose.build.yaml up --build -d --wait
docker compose -f deploy/compose.yaml exec olp olp setup-token
```

Open the printed setup link and paste the token to create the first owner.
On a fresh install the console is available before the gateway passes its
first readiness check.
Follow [Getting Started](docs/getting-started.md#connect-and-activate-a-provider)
to activate a provider, publish a route and issue a key. Ordinary inference clients use the route slug as their model name.
[Code mode](docs/use/code-mode.md#client-configuration) puts the slug in the
URL and uses a model name or alias in the request.

After publishing, run `docker compose -f deploy/compose.yaml exec olp olp health-probe`
to check inference readiness. Follow the [first request](docs/getting-started.md#make-the-first-request)
to verify the key, route and provider together.

## Find a guide

The [handbook](docs/README.md) covers [client setup](docs/use/clients.md),
[protocol compatibility](docs/use/compatibility.md), [subscription-backed
coding routes](docs/use/code-mode.md) and [management automation](docs/operate/automation.md).
For production, see [Deployment](docs/operate/deployment.md) and
[Operations](docs/operate/operations.md). For local development, start with
[Contributing](CONTRIBUTING.md) and [Testing](tests/README.md).

## Project status

OpenLLMProxy is still a work in progress. During 0.x, releases may change
the management API, configuration and storage formats. OLP therefore makes no
compatibility, upgrade, mixed-version or rollback promises. Check the
[unreleased changes](CHANGELOG.md#unreleased) and [upgrade procedure](docs/operate/deployment.md#upgrade-an-existing-release)
before pointing a new build at an existing installation.

## License and participation

OpenLLMProxy is licensed under [AGPL-3.0-only](LICENSE), including Section 13
source disclosure obligations for modified network deployments. The project
owner reserves the right to change the license for future releases and to offer
commercial or alternative licenses. See the [licensing policy](LICENSING.md)
and [NOTICE](NOTICE) for full scope, trademark terms and commercial licensing
inquiries (`support@mail.tyk.sh`).

All contributions are governed by the [Contributor License Agreement](CLA.md),
which grants the project owner sublicensing and relicensing rights while you
retain copyright in your work. Report vulnerabilities privately under the
[security policy](SECURITY.md). Participation follows the
[Code of Conduct](CODE_OF_CONDUCT.md).
