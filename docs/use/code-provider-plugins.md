# Code Mode provider plugins

Install a provider once, then connect as many accounts as you need. OLP stores the approved bundle in PostgreSQL. Installation ends when you approve the bundle. OLP creates no provider account, starts no sign-in flow and keeps no runner container running.

Choose [paired setup](#pair-a-local-computer) if the provider needs a browser, CLI or desktop session on your computer. For installations that cannot fetch packages, see [air-gapped staging](#stage-a-build-for-an-air-gapped-installation). [WebAssembly plugins](plugins.md) have a separate approval process.

## Stage a provider

As an installation owner, open **Plugins**, choose **Discover** and search by provider name, provider ID or package. Select **Install** to start staging. OLP verifies the community registry, prepares the package in an isolated container and removes the container after inspection. Only provider plugins appear in the Magpie catalog.

![Discover showing installed and available community providers](../images/code-plugin-registry.png)

You can use the same browser from **Code mode** under **Accounts** by choosing **Add plugin account**, or from **Set up a client** by choosing **Connect a Magpie / community provider**. You can install several plugins without leaving setup.

For a custom package, open **Custom +**. Choose **npm / Git URL** for an npm package or HTTPS Git URL with a ref, or **Upload JS/TS/tgz** for a JS, MJS, TS or TGZ file. Pin a version or commit so you can identify the code you reviewed. Select **Advanced** to include the pi runtime for a pi extension. If staging fails, expand the logs, check the source and dependencies, then retry or edit the source.

**Provider code can read prompts, tool results, replies and sign-in data.** Review the package and its dependencies, and check that the upstream terms permit your use. A successful stage only shows that OLP could prepare and inspect the package.

## Review network access

Review each suggested origin and the reason OLP found it. A provider might use separate hosts for sign-in, token renewal, model discovery and inference. An origin includes the scheme, host and port. Approving it allows requests to any path on that origin.

| Trust mode | What the provider can reach | When to choose it |
| --- | --- | --- |
| `allowlist` | Only the exact origins you approve. An empty list blocks all provider destinations. | Start here when you know the endpoints. |
| `public_https` | Public HTTPS destinations on port 443, including hosts absent from the suggestions. Private and loopback addresses are blocked. | Use only if you trust the code to choose destinations and cannot list them in advance. |

For example, if discovery uses `https://api.example.org` and sign-in uses `https://login.example.org`, approve those two origins. If renewal later fails, check the blocked origins and verify the destination with the provider before expanding access.

Check the version and expand **Build details** to verify the resolved source, exports and digest. Choose **Approve installation** for a community provider or **Approve build** for a custom package. **Installed** identifies approved community builds. A custom package with the same name does not count as a community install.

To change network access for a staged bundle, open **Installed**, choose **Permissions** beside the build and select **Save permissions**. Accounts on that build share its permissions. The console displays CLI build permissions as read-only.

The console uses `PATCH /api/v1/code/plugin-builds/{id}/permissions` with an installation owner's browser session and `X-CSRF-Token`. Send the build's current ETag in `If-Match` and both `egress_mode` and `allowed_origins` in the body. Use an empty array for no origins. Omitting the header returns `428 precondition_required`. A stale ETag returns `412 etag_mismatch`.

## Pair and activate

Choose **Add account** beside the installed plugin. Check the selected build and project. Choose a provider if the package exports more than one. Edit the suggested account name and expand **Options** only if you need public package settings. Keep credentials out of the JSON.

![Choosing an installed provider in Code Mode Accounts](../images/code-plugin-accounts.png)

Choose **Launch & Connect** to start a managed runner, then **Sign in** and follow the prompts. Repeat **Add account** to connect another account on the same build. Each account has its own container and encrypted state. Accounts share the immutable bundle and the network permissions approved for that build.

Finish any browser or device-code step and refresh discovery. Choose a protocol and only the models your account can use. Enable route translation if your client speaks a different protocol. Choose billing and activate the account.

**Included** is for usage covered by the plan. **Metered** requires paid participation and an explicit paid or fallback target. Select the matching published billing provider and slot, then the metered runner for that model. OLP applies the billing profile's price, caps and restrictions. The plugin calls the upstream with its own sign-in. A metered runner cannot silently enter the included pool. Paid requests use the billing profile's native protocol and require known pricing. An unknown billable result retains monetary exposure.

Check the [paid target settings](code-mode.md#paid-api-targets-and-paid-fallback)
before diagnosing an interrupted metered stream. With `runner_id` set,
the runner owns the upstream exchange. Check its [live logs](#check-live-logs-and-upgrade)
for transport errors and the paid attempt for usage and settlement.

## Publish and verify

Add the activated accounts to a pool, select the models on the route and publish. A pool can include accounts from different plugins. Open the generated client configuration and list models with an inference key assigned to the pool. Replace `studio` with your route name.

```sh
curl -fsS -H "Authorization: Bearer $OLP_API_KEY" https://olp.example.org/code/studio/v1/models
```

Send a request and check **Activity** for the selected account and token counts. OLP pins the conversation to the account. It does not replay a broken stream after dispatch.

## Check live logs and upgrade

By default, OLP hibernates a managed container after 15 minutes of inactivity. The next request wakes it automatically and can wait up to 20 seconds for startup. A sleeping account needs no manual restart. If startup times out, open the account’s live logs, check its sign-in status and review blocked origins. The default limit is 32 containers.

In **Plugins**, open **Installed**, expand **Build details** and choose **Upgrade** to stage a replacement. Review the new version, digest, exports and any changes to the suggested origins before approving it. Check model discovery and send a request through the published route after upgrading.

To permanently disable a build and stop its active work, choose **Revoke** in **Build details**.

## Pair a local computer

Choose **Connect Local Computer** in **Accounts** when sign-in must stay on your computer. Local pairing requires an explicit origin allowlist. For a build using `public_https`, change its permissions to **Strict origin allowlist** or use a managed container. Install the matching Linux `olp-runner` binary, Bun 1.5.0, Bubblewrap at `/usr/bin/bwrap` and system CA certificates. The sandbox needs unprivileged user namespaces and a writable private directory.

Choose **Generate connect command** and run the command on that computer. The single-use code expires after 10 minutes. Keep the code private. In a split deployment, use the HTTPS control origin and allow WebSocket upgrades for `/code-runners/v1/connect`.

```sh
olp-runner connect --server https://olp.example.org --code "$CONNECT_CODE"
```

Confirm the digest and grants, then follow the sign-in prompts. The command saves the account locally, prints its directory and starts serving. Keep it running and finish activation in the wizard. Protect the directory like a credential. To reconnect later, use `olp-runner serve --account "$ACCOUNT_DIR" --server https://olp.example.org` with the directory it printed.

A paired computer sees the requests it serves. Use a managed-only pool if project data must stay off personal devices. New conversations skip offline accounts. A conversation pinned to an offline computer must wait for it to reconnect.

For a personal pool, a project manager assigns the developer’s keys and the developer attaches their paired account. For a team, open **Paired account sharing** and offer the pool and exact model subset. A project approver accepts the share and publishes the affected routes. Either party can withdraw the share, which also removes access for pinned conversations. Only the device owner can unpair the account.

## Stage a build for an air-gapped installation

Use the same Linux prerequisites as for pairing. On a connected staging host, prepare a clean package directory and install Node and npm if dependencies need fetching. Change the example origin to the provider endpoint you intend to allow. Use a new output directory for each build.

```sh
printf '%s\n' '{"origins":["https://api.example.org"],"files":[],"executables":[]}' > grants.json
olp-runner stage --source ./provider --dir ./provider-build --permissions grants.json > manifest.json
```

For fully offline staging, supply a self-contained local source file with no downloads and set `OLP_RUNNER_RUNTIME_DIR` to a directory containing the matching runner image’s `host.js`, `pi.js` and `LICENSE`. The runner verifies their digests. Add `--models models.json` for a local model catalog or `--pi` for a pi extension.

Transfer the build directory and public manifest through your approved offline process. In **Plugins**, open **Custom +** and expand **Advanced · Approve a CLI manifest**. Import the staged manifest, compare the digest and grants, and approve the build. The manifest describes the build but does not contain its code. On the target computer, replace `PROVIDER_ID` with an export from the manifest.

```sh
olp-runner pair --dir ./provider-build --account ./account --provider PROVIDER_ID --placement paired
olp-runner login --account ./account
```

Paste the public pairing JSON into **Pair runner** in Code Mode and start `olp-runner serve` with `--account ./account` and the control origin. Keep the account directory and sign-in responses private. The runner still needs access to OLP and the approved provider endpoints.

## Deployment requirements

Use matching OLP and runner images with managed container support. The OLP image must support `plugin-docker-proxy` and generate `olp_plugin_proxy_token` during `init-secrets`. Compose starts the proxy by default. Only the proxy mounts the Docker socket. The host socket defaults to `/var/run/docker.sock`. Set `OLP_DOCKER_SOCKET_PATH` to the host socket path and `OLP_DOCKER_SOCKET_GID` to the socket group as seen inside the proxy if it differs from 998.

For rootless Docker, a typical socket owned by the daemon user and its primary group maps to group 0 inside the container. Use the same rootless daemon for Compose and the runner image.

```sh
export OLP_DOCKER_SOCKET_PATH="$XDG_RUNTIME_DIR/docker.sock"
export OLP_DOCKER_SOCKET_GID=0
docker compose -f deploy/compose.yaml up -d
```

When running multiple Compose installations on one host, set a unique `OLP_PLUGIN_DOCKER_NETWORK` and `OLP_PLUGIN_DOCKER_SCOPE` for each. The isolated runner network has no direct internet access. Keep the Docker proxy on port 2375 and the egress proxy on port 8081 internal.

Helm leaves the runtime disabled by default. Set `pluginRuntime.enabled=true` with a ClusterIP control Service and a network plugin that enforces NetworkPolicy. Use a dedicated namespace for runners. If you supply an existing namespace, set `pluginRuntime.createNamespace=false` and enforce the restricted Pod Security Standard there. Control and worker need access to the Kubernetes API. If you restrict their egress, allow that API in your cluster policy.
