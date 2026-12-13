<script lang="ts">
  import OidcConfigurationPanel from '#lib/features/identity/oidc/OidcConfigurationPanel.svelte';
  import SAMLConfigurationPanel from '#lib/features/identity/saml/SAMLConfigurationPanel.svelte';
</script>

<p class="lede">
  Let people sign in with your company identity provider. Set up OpenID Connect or SAML, whichever your provider
  supports.
</p>
<OidcConfigurationPanel />
<SAMLConfigurationPanel />
