# Licensing Policy

This document summarizes how OpenLLMProxy is licensed, what obligations apply
to users and operators, how contributions are accepted, and how future
relicensing or commercial licensing works. It is provided for clarity and does
not constitute legal advice. In the event of any conflict between this summary
and [LICENSE](LICENSE) or [CLA.md](CLA.md), those agreements govern.

## Default open-source license and scope

OpenLLMProxy is licensed under the GNU Affero General Public License v3.0 only
(`AGPL-3.0-only`). The complete verbatim text lives in [LICENSE](LICENSE), and
the Helm chart carries an identical copy at [deploy/helm/LICENSE](deploy/helm/LICENSE).

Unless a file or subdirectory explicitly carries a different license notice,
`AGPL-3.0-only` applies to the entire repository. That scope includes the
gateway and control plane, the web console, the CLI, the Helm chart and
deployment manifests, the documentation, and the public Go and TypeScript SDKs
and plugin templates under `plugin/`, `management/`, `inference/`, and
`guardrails/`.

## AGPL-3.0-only obligations

Using OpenLLMProxy under `AGPL-3.0-only` carries copyleft obligations when you
distribute copies or operate a modified version as a network service.

When you distribute unmodified or modified copies of OpenLLMProxy (including
binaries, container images, or source archives), you must preserve existing
copyright and license notices, keep `LICENSE` and `NOTICE` intact, and provide
recipients with the Corresponding Source under `AGPL-3.0-only`.

Under Section 13 of `AGPL-3.0-only`, if you modify OpenLLMProxy and allow users
to interact with the modified version remotely through a computer network (for
example by hosting a modified gateway, management API, or console for internal
or external users), your modified version must prominently offer all users
interacting with it remotely an opportunity to receive the Corresponding Source
of your modified version at no charge under `AGPL-3.0-only`.

## Relicensing and commercial licensing

OpenLLMProxy Maintainers (`tyk-swe`) reserve the right to change the license of
future releases of OpenLLMProxy and to offer commercial or alternative license
agreements alongside `AGPL-3.0-only`.

Existing releases already published under `AGPL-3.0-only` remain available under
`AGPL-3.0-only` according to the terms of that license. Future versions,
enterprise distributions, or private licensing arrangements may be offered
under different open-source, source-available, or commercial terms.

Organizations that want to modify and deploy OpenLLMProxy without the
copyleft and network source disclosure requirements of `AGPL-3.0-only`, or that
need commercial licensing terms, can contact `support@mail.tyk.sh`.

## Contributions

All contributions to OpenLLMProxy are governed by the
[Contributor License Agreement](CLA.md). Contributors keep copyright ownership
of their work and grant OpenLLMProxy Maintainers (`tyk-swe`) a perpetual,
irrevocable copyright and patent license that includes the right to sublicense
and relicense contributions under alternative or commercial licenses.

Contributors should read [CLA.md](CLA.md) and
[CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request and confirm
acceptance in the pull request template.

## Third-party dependencies and embedded data

To keep OpenLLMProxy eligible for future relicensing and commercial licensing,
third-party Go dependencies compiled into the binary must use permissive or
weak file-level copyleft licenses (`Apache-2.0`, `BSD-2-Clause`,
`BSD-3-Clause`, `ISC`, `MIT`, `MPL-2.0`, `Unicode-DFS-2016`, `Unicode-3.0`).
Third-party strong-copyleft dependencies (such as AGPL, GPL, or LGPL) are
disallowed and rejected by `scripts/check-dependencies.sh`.

Embedded OpenAI token rank tables under
`internal/domain/operations/tokenization/estimate/ranks/` are distributed under
tiktoken's MIT license, preserved in
[ranks/LICENSE](internal/domain/operations/tokenization/estimate/ranks/LICENSE)
and listed in [NOTICE](NOTICE).

## Trademarks and branding

Consistent with Section 7(e) of `AGPL-3.0-only`, the copyright license in
[LICENSE](LICENSE) does not grant any trademark, service mark, trade name, or
branding rights in "OpenLLMProxy", "OLP", or associated logos and marks.
Forks, modified builds, and third-party hosted services must not use those
names or marks in a way that suggests official affiliation or endorsement by
OpenLLMProxy Maintainers (`tyk-swe`).
