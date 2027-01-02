# External secrets and wrapped master keys

An installation can keep its master keys wrapped by an external key service and
resolve selected provider credentials from an external secret store at runtime.
Supported stores cover AWS, Google Cloud, Azure and Vault. The deployment's
workload identity supplies access, while provider credential values remain in
their owning store.

The resolver uses a 15-second HTTP timeout and caps SDK and REST responses at
256 KiB. Resolved provider secrets must be non-empty and at most 64 KiB.
HashiCorp Vault and Azure Key Vault data requests follow the
[provider egress policy](configuration.md#provider-egress-policy) and refuse
redirects. AWS and Google Cloud requests use the default HTTP transport,
as do Azure identity requests. Allow network access to both identity and service endpoints.

## Azure Key Vault URLs

Use HTTPS with one vault name before `.vault.azure.net`,
`.vault.usgovcloudapi.net` or `.vault.azure.cn`. OLP selects the token scope
from that suffix. The name must be 3 to 24 letters, digits or hyphens, start
with a letter and end with a letter or digit. Omit the port, user information,
query string and fragment. For a private endpoint, keep the vault hostname,
configure DNS and allow its private addresses under strict egress.

| Purpose | URL | Where the version goes |
| --- | --- | --- |
| Provider credential | `https://team-vault.vault.azure.net/secrets/provider` | Set `version` separately in the reference to pin the 32-character version |
| Master-key wrapping | `https://team-vault.vault.azure.net/keys/storage/VERSION` | Replace `VERSION` in the key ID with the 32-character version |

Check wrapped key IDs before restarting a process. An invalid ID prevents
startup. An inaccessible provider secret can instead leave a new runtime
generation pending.

## Wrapped key rings

Mount an owner-readable ring through `OLP_MASTER_KEY_FILE`. Each version contains
exactly one `key` (the existing 32-byte hex or base64 format) or `wrapped` entry:

```json
{
  "active_version": 2,
  "keys": [
    {"version": 1, "wrapped": {"store": "aws", "region": "us-east-1", "key_id": "arn:aws:kms:us-east-1:123456789012:key/key-id", "ciphertext": "BASE64_CIPHERTEXT"}},
    {"version": 2, "wrapped": {"store": "gcp", "key_id": "projects/project/locations/global/keyRings/olp/cryptoKeys/storage", "ciphertext": "BASE64_CIPHERTEXT"}}
  ]
}
```

AWS uses KMS Decrypt, where an optional `context` map must match the encryption
context used to wrap the key. Google Cloud uses Cloud KMS Decrypt with CRC32C
verification. Azure uses a versioned
`https://VAULT.vault.azure.net/keys/NAME/VERSION` key ID, RSA-OAEP-256 and
base64url ciphertext. Vault uses a `/v1/...` Transit key URL whose
second-to-last path segment is `keys` (for example
`https://VAULT/v1/transit/keys/KEY`) and `vault:vN:...` ciphertext. Every
unwrapped result must be exactly 32 bytes. An unavailable or unauthorized key
prevents startup, and OLP never substitutes another version.

Use the existing `master-key status`, `master-key reencrypt` and
`master-key verify-retirement` commands with the mounted wrapped ring. Keep old
versions while records or restored backups still need them. Rotate the
installation's active version and re-encrypt records before retiring the old
wrapping key. Changing only the KMS wrapping key leaves OLP's data-key version
and sealed-record bindings unchanged.

## Workload identities

AWS uses the SDK credential chain, Google uses Application Default Credentials, and Azure uses workload identity federation (`AZURE_TENANT_ID`, `AZURE_CLIENT_ID`, `AZURE_FEDERATED_TOKEN_FILE`) or managed identity. Grant only decrypt access for the selected wrapping keys and read access to the referenced provider secrets.

For HashiCorp Vault, configure `OLP_VAULT_ADDR`, `OLP_VAULT_ROLE`, `OLP_VAULT_JWT_FILE`, and optional `OLP_VAULT_AUTH_MOUNT` (see [external secret variables](configuration.md#external-secret-and-ambient-variables) for origin and JWT file requirements). All Vault references and wrapped keys must match `OLP_VAULT_ADDR` before OLP reads or exchanges the projected JWT. In strict mode, private Vault destinations need explicit `OLP_PROVIDER_EGRESS_ALLOW_CIDRS` entries (and `OLP_PROVIDER_EGRESS_ALLOW_HTTP_HOSTS` for plain HTTP, though production secret stores should use HTTPS). Mount federation files and CA trust into every gateway, control, and worker process that resolves credentials or unwraps the ring.

## Pinned provider references

Provider creation, credential rotation and slot writes accept
`credential_reference` instead of a plaintext `credential`:

```json
{"store":"gcp","secret_id":"projects/project/secrets/provider","version":"3"}
```

For repeatable deployments, set `version` to a specific store version.
Set `region` only for AWS. Vault requires `field`. For AWS, Google Cloud
and Azure, omit `field` to use the whole secret or supply it to select a
top-level string from a JSON object. Field names are limited to 128 bytes.

| Store | Required reference fields | Pinned version |
| --- | --- | --- |
| `aws` | `region` and a secret ID or ARN in `secret_id` | 32 to 64 ASCII letters, digits or hyphens |
| `gcp` | `secret_id` in the form `projects/PROJECT/secrets/SECRET` | 1 to 19 decimal digits as a string, no leading zero |
| `azure` | Key Vault secret URL such as `https://VAULT.vault.azure.net/secrets/NAME` in `secret_id` | 32-character version |
| `vault` | KV v2 API URL such as `https://VAULT/v1/MOUNT/data/PATH` in `secret_id`, plus `field` naming the credential string | 1 to 19 decimal digits as a string, no leading zero |

In the API, omitting `version`, leaving it empty or using `latest` or
`AWSCURRENT` requests the current version. The console reference editor
requires a nonempty version, so use an alias or a pinned version there. OLP stores the chosen reference, including any alias. A later
lookup of an alias can return a different value without a new OLP publication.
Allow for the credential cache described below when rotating a secret.

Vault KV v2 URLs must use HTTP or HTTPS and start their path with `/v1/`.
Path segments can contain letters, digits, underscores, periods and hyphens.
OLP rejects `.` and `..` segments, userinfo, query strings and fragments.
For a pinned version, OLP adds `?version=<version>` and verifies that the
returned metadata matches. It rejects deleted or destroyed versions.
References cannot be used for grant enrollment or provider network identities.

Creating or rotating an external reference requires installation-wide
`settings` authority in addition to provider configuration authority. This
approves the exact reference for its owning provider and project.
Project managers can use already-approved references belonging to that provider,
while being prevented from introducing arbitrary references through creation,
rotation or slots. The provider credential boundary also prevents moving an
approved version to another endpoint, network identity or authentication
profile. Configuration promotion with external bindings requires the same
`settings` authority.

The console offers an external-version choice when creating providers, adding
slots or staging rotation. Validate the slot and certify its models before
activation. Rotation resolves and validates the new version against the
upstream before staging it. Published revisions retain their immutable OLP
credential ID and store reference until explicitly activated.

When a gateway installs a generation, it reads the pinned references in a
database transaction and closes that transaction before contacting the
secret stores. Each refresh runs up to eight lookups concurrently. If an
initial lookup fails, the gateway keeps the previous generation and retries
the pending one. Check desired and installed generations in **Health**. A first installation has no previous generation
and stays unready. See [runtime publication](../develop/architecture.md#runtime-publication-and-authority).

Reference-only versions store metadata rather than copied credential values.
The sole runtime credential source caches at most 128 resolved values for one
minute, negatively caches failed resolutions for five seconds, coalesces
concurrent reads, evicts the least recently used idle entry when full, and
clears expired or evicted buffers. The gateway's five-second poll renews a
cached value during the last ten seconds before it expires. Neither expiry nor
a pending lookup makes a credential ineligible, and a request that finds no
current value waits for the lookup. The gateway limits each lookup to five
seconds and lets it finish even if the request that started it gives up. A
failed early renewal keeps the cached value until it expires. Failed reads
never serve expired values or fall back to a sealed credential. A reference
that failed to resolve stays ineligible until a lookup succeeds, and route
plans mark it as
`credential_external_secret_unavailable`. Ordinary revocation and the 60-second
authority-age boundary continue to take precedence. The gateway rechecks
credential eligibility after each remote lookup, including for historical
resource pins.

## Configuration promotion

Exports retain logical credential references, without store bindings or
resolved values. Supply destination-specific `external_credential_bindings`
alongside the artifact when planning and applying. A name cannot also appear
in `secret_bindings`:

```json
{"provider/primary":{"store":"gcp","secret_id":"projects/destination/secrets/provider","version":"3"}}
```

The CLI accepts this map through `--external-bindings-file` on `config plan`
and `config apply` (see [configuration promotion](automation.md#configuration-promotion)).
Saved plans retain only a digest of the external binding map, so supply the
same references again when applying. Changed references require a new plan.
Imported providers remain drafts and must validate their destination
credential before activation.
