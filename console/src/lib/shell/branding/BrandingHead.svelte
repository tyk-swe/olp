<script lang="ts">
  import { useBranding } from './api';
  import { applyBrand } from './brand';

  const branding = useBranding();
  const icon = document.querySelector<HTMLLinkElement>('link[rel="icon"]');
  const defaultIcon = icon?.href ?? '';

  $effect(() => {
    applyBrand(document.documentElement.style, branding.data?.accent_scale);
  });

  $effect(() => {
    if (icon) icon.href = branding.data?.logo || defaultIcon;
  });
</script>
