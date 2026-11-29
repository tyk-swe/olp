<script lang="ts">
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import { parseThemeChoice, useTheme } from './theme.svelte';

  const theme = useTheme();
  const id = $props.id();
</script>

<SegmentedRadioGroup
  label="Theme"
  name="theme-{id}"
  iconsOnly
  value={theme.choice}
  items={[
    { value: 'system', label: 'System', icon: 'monitor' },
    { value: 'light', label: 'Light', icon: 'sun' },
    { value: 'dark', label: 'Dark', icon: 'moon' }
  ]}
  onChange={(value) => theme.select(parseThemeChoice(value))}
/>
