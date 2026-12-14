# Code Mode provider plugins

Use a Magpie, OpenCode server or pi provider through an existing [Code Mode route](code-mode.md). The optional `olp-runner` runs the package and signs in to one account. OLP selects the account, enforces the key and route policy, pins the conversation and accounts for the attempt. Native adapters and [WebAssembly plugins](plugins.md) work without the runner.

Each runner serves one provider export from an approved build. Run another instance with a different account directory to use a second account or export. A package may expose several protocols. Choose one at activation and enable route translation if clients speak another protocol. These runners serve HTTP and server-sent events. Installing a provider does not enable bundled middleware, console pages, search tools or agent setup.

## Choose where to sign in

| Placement | Where to run it | Who controls sign-in | Where account state lives |
| --- | --- | --- | --- |
| Managed | A host operated by the installation owner | The owner pairs it and follows the provider prompts in the console | OLP's encrypted secret store. The runner uses private temporary storage while connected. |
| Paired | The computer with the browser, CLI or desktop app | A project member with key access signs in locally | The private account directory on that computer. Back it up and protect it like a credential. |

**The computer and the provider code can see the prompt, code, tool results and reply.** Use a managed-only pool when project data must stay off personal computers. Review the package, its dependencies and its upstream terms before using it. A registry listing, a successful import or a model list does not establish approval, entitlement, pricing or live compatibility.

## Prepare the host

Use the Linux runner binary for your architecture or build it from this checkout.

```sh
make build-runner
export PATH="$PWD/.local/bin:$PATH"
olp-runner --help
```

The host needs Bun 1.4.5, Bubblewrap at `/usr/bin/bwrap`, working unprivileged user namespaces, system CA certificates and a writable private directory. Managed placement also needs `/dev/shm`. Install Node and npm for npm sources or packages with dependencies. Use npm with registry-only dependency controls, such as npm 12.2.3. Staging disables install scripts. The runner refuses to run without its sandbox.

In split deployments, point the runner at the **control** origin. Forward WebSocket upgrades for `/code-runners/v1/connect` there and include the device in the management network policy. The runner opens an outbound connection. Use HTTPS except on loopback. Gateway and control replicas need the same installation, key ring and Valkey instance to pass requests between processes. The relay encrypts requests and replies over transient Pub/Sub. A single `olp all` process can dispatch directly.

## Stage and approve

Open **Plugins**, select **Manage provider builds**, then **Browse community providers**. Choose a package to generate a command. The CLI prints the same pinned provider catalog with `olp-runner registry`. The catalog and the [Magpie host](https://github.com/yetone/magpie/tree/235802f61a5f63e30ebc08f1ba266bdc1fae8191/internal/plugin) are verified at staging. Packages in the community namespace come from the pinned [community repository](https://github.com/magpie-community/plugins/tree/be2f1e1d15ab633a78144cf2922a3e4ad58a30b0). Other listed packages resolve through npm. Review the resolved source and version every time.

![Community catalog and the staging command for the selected package](../images/code-plugin-registry.png)

For example, this grants a local LiteLLM proxy as the only network destination. Substitute the exact origin you operate.

```sh
printf '%s\n' '{"origins":["http://127.0.0.1:4000"],"files":[],"executables":[]}' > grants.json
olp-runner stage --source community:magpie-provider-litellm --dir ./litellm-build --permissions grants.json
```

Other sources include `npm:package@version`, `git+https://github.com/owner/repository#FULL_COMMIT:subdirectory`, a package directory or a single JS, MJS or TS file. Use `--pi` to include the pi runtime for an extension. Supply `--models models.json` for packages that rely on a local models.dev catalog snapshot. Stage local source from a clean package directory. Use a new destination each time.

Inspection runs with no account, no application grants and no network access. For execution, list only the exact HTTPS origins for discovery, sign-in, renewal and inference. Plain HTTP is limited to explicitly named loopback ports. File grants are absolute paths mounted read-only. Home-relative app files also appear under the isolated home. Executable grants name individual binaries. They run inside the same sandbox. Neither an interactive desktop session nor a general shell is shared. A CLI that needs extra resources, direct network sockets or a writable desktop profile can fail here. Do not grant an entire home directory.

Paste the printed manifest into **Staged manifest JSON**, select **Review build**, check the package, runtime, exports and grants, then **Approve build**. Approval requires an installation owner signed in through the console. Share only the public manifest and pairing JSON. Keep the account directory, sign-in responses and provider keys private.

## Pair and activate

For a paired computer, run these commands on that computer. Confirm the displayed digest and grants before accepting. Follow the terminal prompts, including a browser or device-code step when the provider requests one.

```sh
olp-runner pair --dir ./litellm-build --account ./my-account --provider litellm --placement paired
olp-runner login --account ./my-account
```

For managed placement use `--placement managed` and skip the terminal login. Use `--options settings.json` on the pair command for public package settings. A settings digest binds the pairing to those values. Use sign-in prompts for secrets.

In **Code mode**, open **Accounts**, then **Runner providers** and **Pair runner**. Choose the project and placement, name the account and paste the public output from `pair`. Start the runner and keep it running.

```sh
olp-runner serve --account ./my-account --server https://olp.example.org
```

Select **Refresh status**. For managed accounts choose the sign-in method and finish the prompts. An interrupted login may depend on a callback in the original process. Clear the pending step and start the login again if it expired. Use **Refresh discovery** to check the account's models. Package defaults may be available when discovery fails. Only select models covered by this account.

Choose the protocol, models and billing, then **Activate account**. Chat Completions, Messages and Responses use the corresponding Code Mode paths. pi uses Messages. Google Gemini requires protocol translation. Providers that expose only images, video or other non-chat operations have no eligible text models.

**Included** is for usage covered by the plan. **Metered** requires paid participation and an explicit paid or fallback target. Select the matching published billing provider and slot, then the metered runner for that model. OLP applies the billing profile's price, caps and restrictions. The plugin calls the upstream with its own sign-in. A metered runner cannot silently enter the included pool. Paid requests use the billing profile's native protocol and require known pricing. An unknown billable result retains monetary exposure.

## Publish and share

![Code Mode accounts showing managed and paired placements, billing and eligibility](../images/code-plugin-accounts.png)

A project manager can create a personal pool for a developer and assign the developer’s own keys. Attaching a runner does not grant permission to issue keys. An assigned project viewer needs a key they already own in that project. The developer can attach or detach their paired account in **Runner providers** without permission to edit the pool or anyone else’s routes. Attaching makes the selected models visible to the manager when editing that pool’s routes. It does not grant access to private sign-in details or to models that were never activated. A manager selects the route models and publishes. Managed accounts use the usual pool editor. Open the generated client configuration or check the visible models with an assigned inference key.

```sh
curl -fsS -H "Authorization: Bearer $OLP_API_KEY" https://olp.example.org/code/studio/v1/models
```

For a team, the device owner opens **Paired account sharing** on the Accounts page and offers the account, pool and exact model subset. A project approver with configuration and change access must accept that offer. Approval attaches the account. Publish the affected routes to use it. The owner or project approver can withdraw the share. Only the device owner can unpair it. When the provider supplies a stable account identifier, a different account at discovery invalidates the binding. For packages without that signal, disconnect before switching local accounts and create a new pairing. Withdrawal removes only that pool's access, including subsequent turns on pinned threads.

New conversations skip unavailable accounts. An existing pin to an offline computer refuses the turn. A broken stream after dispatch is never silently replayed. Inspect **Activity** for the attempt and observed token counts. A plugin's usage card describes its upstream allowance. It cannot prove a hard token bound. Use **Load usage**, **Check in**, provider actions or **Renew** only when the account offers them.

Stage upgrades beside the existing build, review the changes, and pair the replacement separately. Switch pool assignments and republish. To roll back, restore the earlier eligible account and republish while its approval and sharing grants are still valid. Revocation is permanent for that pairing or build. Pair again to change provider identity, sign-in, settings, protocol or billing. Runner accounts and consent belong to one installation and cannot be carried to another by configuration promotion.
