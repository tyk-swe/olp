# Security policy

## Supported versions

OpenLLMProxy is a 0.x work in progress. Security fixes target the latest
published 0.x release only, and earlier releases receive no fixes. The
development branch also accepts vulnerability reports, including unreleased
changes.

| Version | Security support |
| --- | --- |
| Latest 0.x release | Supported |
| Earlier 0.x releases | Unsupported |
| Development branch | Reports accepted, and fixes land before release |

Report suspected vulnerabilities in any version because upgrading is not a
prerequisite for reporting. A package version in a source checkout does not
establish that the checkout is a published release. Include the output of
`olp version` and the image digest or source commit if available. For a
Compose installation, run `docker compose -f deploy/compose.yaml exec olp olp version`
from the repository root.

## Security architecture

The [security architecture guide](docs/develop/security.md) describes the boundaries
OpenLLMProxy defends, how every call is authorized, how secrets are held, and
the known non-goals and residual risks.

## Reporting a vulnerability

Report suspected vulnerabilities privately to `support@mail.tyk.sh`, and do not
open a public issue or pull request. Include the affected version, impact,
reproduction steps, and any mitigation. Never send production credentials,
API keys, prompts, model outputs, session cookies, or customer data. Omit
setup tokens, one-time key dialogs and private conversation state from
screenshots or transcripts.

Maintainers acknowledge reports through the same private channel within
three business days. Within fourteen days of acknowledgement you receive a
validation status and either a remediation plan or a rejection rationale.
Release timing and disclosure are then coordinated according to severity and
exploitability.
