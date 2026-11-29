<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import OidcConfigurationPanel from '#lib/features/identity/oidc/OidcConfigurationPanel.svelte';
  import SAMLConfigurationPanel from '#lib/features/identity/saml/SAMLConfigurationPanel.svelte';
</script>

<PageTitle title="Single sign-on" />

<p class="lede">
  Let people sign in with your company identity provider. Set up OpenID Connect
  or SAML, whichever your provider supports.
</p>
<OidcConfigurationPanel />
<SAMLConfigurationPanel />
