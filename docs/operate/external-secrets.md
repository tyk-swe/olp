# External secrets and wrapped master keys

An installation can keep its master keys wrapped by an external key service and
resolve selected provider credentials from an external secret store at runtime.
Supported stores cover AWS, Google Cloud, Azure and Vault. The deployment's
workload identity supplies access, while provider credential values remain in
their owning store.

Every service and identity exchange follows the provider egress policy. Requests
use verified TLS with a 15-second HTTP timeout, a 256 KiB response body cap on
both SDK and REST calls, and redirects refused. Resolved provider secrets must
be non-empty and at most 64 KiB.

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

AWS uses the SDK credential chain, Google uses Application Default Credentials, and Azure uses workload identity federation (`AZURE_TENANT_ID`, `AZURE_CLIENT_ID`, `AZURE_FEDERATED_TOKEN_FILE`) or managed identity. Grant only decrypt access for the selected wrapping keys and read access to the pinned provider-secret versions.

For HashiCorp Vault, configure `OLP_VAULT_ADDR`, `OLP_VAULT_ROLE`, `OLP_VAULT_JWT_FILE`, and optional `OLP_VAULT_AUTH_MOUNT` (see [external secret variables](configuration.md#external-secret-and-ambient-variables) for exact origin and file permission rules). All Vault references and wrapped keys must match `OLP_VAULT_ADDR` before OLP reads or exchanges the projected JWT. Private Vault and metadata-service destinations need explicit `OLP_PROVIDER_EGRESS_ALLOW_CIDRS` entries (and `OLP_PROVIDER_EGRESS_ALLOW_HTTP_HOSTS` for plain HTTP, though production secret stores should use HTTPS). Mount federation files and CA trust into every gateway, control, and worker process that resolves credentials or unwraps the ring.

## Pinned provider references

Provider creation, credential rotation and slot writes accept
`credential_reference` instead of a plaintext `credential`:

```json
{"store":"gcp","secret_id":"projects/project/secrets/provider","version":"3"}
```

AWS Secrets Manager requires `region`, a secret ID or ARN and an immutable 32 to
64 character version ID. Google Secret Manager requires the
`projects/PROJECT/secrets/SECRET` resource and a numeric version. Azure Key
Vault uses `https://VAULT.vault.azure.net/secrets/NAME` and a 32-character
version. Vault KV v2 validates that `secret_id` is an HTTP or HTTPS URL without
userinfo, query, fragment or escaped path characters whose path starts with
`/v1/` and contains only alphanumeric, underscore or hyphen segments (for
example `https://VAULT/v1/MOUNT/data/PATH`), together with a numeric `version`
and the `field` naming the credential string. During resolution, OLP requests
that URL with `?version=<version>`, checks that the returned metadata matches
the pinned version and is neither destroyed nor deleted, and reads the named
field. Version aliases such as `latest` are refused across all stores.
References cannot be used for grant enrollment or provider network identities.

Creating or rotating an external reference requires installation-wide
`settings` authority in addition to provider configuration authority. This
approves the exact pinned reference for its owning provider and project.
Project managers can use already-approved versions belonging to that provider,
while being prevented from introducing arbitrary references through creation,
rotation or slots. The provider credential boundary also prevents moving an
approved version to another endpoint, network identity or authentication
profile. Configuration promotion with external bindings requires the same
`settings` authority.

The console offers an external-version choice when creating providers, adding
slots or staging rotation. Validate the slot and certify its models before
activation. Rotation resolves and validates the new version against the
upstream before staging it. Published revisions retain their immutable OLP
credential ID and store version until explicitly activated.

When a gateway installs a generation, it reads the pinned references in a
database transaction and closes that transaction before contacting the
secret stores. If an initial lookup fails, the gateway keeps the previous
generation and retries the pending one. Check desired and installed
generations in **Health**. A first installation has no previous generation
and stays unready. See [runtime publication](../develop/architecture.md#runtime-publication-and-authority).

Reference-only versions store metadata rather than copied credential values.
The sole runtime credential source caches at most 128 resolved values for one
minute, negatively caches failed resolutions for five seconds, coalesces
concurrent reads, evicts the least recently used idle entry when full, and
clears expired or evicted buffers. Failed reads never serve expired values or
fall back to a sealed credential. Route plans mark unavailable references as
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
Imported providers remain drafts and must validate their pinned destination
credential before activation.
