# Development signing key

`dev-2026a.seed` is the base64 Ed25519 seed of the development signing key. It
is public on purpose and protects nothing, letting local builds and CI tests
sign the reference catalog and the plugin index after an edit with
`make catalog-sign` from the repository root. That target rewrites both
documents in canonical form before signing. Use the [read-only verification
commands](../../../../docs/develop/catalog.md#canonical-form-and-signature) to
check an existing build input.

Only builds without the `release` build tag trust this key. Release builds trust
only the [release keys](../keys.go). The release workflow signs both documents
with the CI release key. See [signing keys](../../../../docs/develop/catalog.md#signing-keys).
