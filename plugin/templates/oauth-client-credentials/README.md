# OAuth 2.0 client credentials template

This template provides a provider plugin for an upstream that accepts
short-lived access tokens issued to OAuth 2.0 clients by the client credentials
grant ([RFC 6749, section 4.4](https://www.rfc-editor.org/rfc/rfc6749#section-4.4)).
During enrollment, the operator creates a client on the authorization server
(`StartGrant` opens that page) and pastes `CLIENT_ID:CLIENT_SECRET`, and the
plugin requests a token with HTTP Basic client authentication. While serving,
gateways send the access token as `Authorization: Bearer`. For refresh, OLP
stores the client credentials encrypted as the grant's refresh token without
ever handing them to a gateway, and runs the grant again before expiry. The
template maps `invalid_client`, `unauthorized_client` and HTTP 401 to
`plugin.CodeInvalidGrant`, which lapses the grant on refresh.

## Adapt it

1. Copy this directory outside the OLP repository. Follow the
   [standalone module setup](../../../docs/develop/plugin-authoring.md#build-outside-the-repository)
   to point the plugin at the SDK from your gateway checkout.
2. Replace `api`, `tokenEndpoint`, `clientsPage` and `scope`, along with the
   manifest's `Origins`, with your upstream's values.
3. Rename the plugin and its profile, and choose the dialect your upstream
   speaks.

This template ships `main.go` without test files. Add unit tests beside
`main.go` by substituting the package `fetch` variable, then build the WebAssembly
reactor.

```sh
GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 GOFLAGS= go build -mod=readonly -trimpath -buildvcs=false -buildmode=c-shared -o plugin.wasm .
```

Building with `-trimpath -buildvcs=false` makes the module's digest
reproducible, which the
[reviewed plugin index](../../../docs/use/plugins.md#reviewed-plugin-index)
requires.

## Before you install it

Every origin the manifest lists is one OLP will let the plugin reach, so list
only the API and the authorization server. Check that the upstream's terms allow
a gateway to hold client credentials, and confirm what the token endpoint
returns for a revoked client so you map it to `plugin.CodeInvalidGrant`.
Check that `expires_in` is positive. If omitted or zero, OLP does not
schedule a refresh before expiry.
