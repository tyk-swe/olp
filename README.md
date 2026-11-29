# OpenLLMProxy

OpenLLMProxy, or OLP, is a self-hosted AI gateway and control plane. It lets a
team connect model providers, certify the exact capabilities it will serve,
publish stable route names and manage access, budgets and attempt-level
accounting from one installation.

The gateway serves OpenAI, Anthropic, Gemini and Bedrock client interfaces
alongside governed agent and MCP tool workflows, cloud retrieval bindings,
guardrails and subscription-backed code mode for coding clients. Its persisted
request history and telemetry are content-free by default. Provider-retained
resources, response caching and optional external capture each have a separate
and explicit storage contract.

## Start here

Read the [handbook](docs/README.md) for the task guides. To install OLP and make
a first request, follow [Getting Started](docs/getting-started.md). The
[Compatibility](docs/use/compatibility.md) guide states which operations are
supported and where protocol translation changes or refuses a request.

Production operators should continue with
[Deployment](docs/operate/deployment.md) and
[Operations](docs/operate/operations.md). Contributors should start with
[Contributing](CONTRIBUTING.md). Test suite selection is covered in
[Testing](tests/README.md).

## Project status

OpenLLMProxy is still a work in progress. During 0.x, releases may change
the management API, configuration and storage formats. OLP therefore makes no
compatibility, upgrade, mixed-version or rollback promises.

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
