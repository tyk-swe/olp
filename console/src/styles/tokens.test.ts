import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';

type Theme = 'light' | 'dark';

const tokensCss = readFileSync(new URL('./tokens.css', import.meta.url), 'utf8');
const baseCss = readFileSync(new URL('./base.css', import.meta.url), 'utf8');
const controlsCss = readFileSync(new URL('./controls.css', import.meta.url), 'utf8');
const surfacesCss = readFileSync(new URL('./surfaces.css', import.meta.url), 'utf8');
const segmentedSvelte = readFileSync(new URL('../lib/components/SegmentedRadioGroup.svelte', import.meta.url), 'utf8');
const switchSvelte = readFileSync(new URL('../lib/components/Switch.svelte', import.meta.url), 'utf8');
const pricingSourcesSvelte = readFileSync(
  new URL('../lib/features/usage/pricing/PricingSourcesPanel.svelte', import.meta.url),
  'utf8'
);
const configurationPanelSvelte = readFileSync(
  new URL('../lib/features/settings/configuration/ConfigurationPanel.svelte', import.meta.url),
  'utf8'
);
const accountEnrollmentSvelte = readFileSync(
  new URL('../lib/features/code-mode/accounts/AccountEnrollment.svelte', import.meta.url),
  'utf8'
);
const modelTagInputSvelte = readFileSync(
  new URL('../lib/features/code-mode/ModelTagInput.svelte', import.meta.url),
  'utf8'
);
const bulkRoutePublishPanelSvelte = readFileSync(
  new URL('../lib/features/routes/BulkRoutePublishPanel.svelte', import.meta.url),
  'utf8'
);
const playgroundPageSvelte = readFileSync(
  new URL('../lib/features/playground/PlaygroundPage.svelte', import.meta.url),
  'utf8'
);
const playgroundCompareViewSvelte = readFileSync(
  new URL('../lib/features/playground/PlaygroundCompareView.svelte', import.meta.url),
  'utf8'
);
const batchJobDetailSvelte = readFileSync(
  new URL('../lib/features/batches/BatchJobDetail.svelte', import.meta.url),
  'utf8'
);
const workloadMappingEditorSvelte = readFileSync(
  new URL('../lib/features/identity/workload-issuers/WorkloadMappingEditor.svelte', import.meta.url),
  'utf8'
);

function parseRootTokens(css: string): Map<string, string> {
  const rootMatch = css.match(/:root\s*\{([\s\S]*?)\}/);
  if (!rootMatch) throw new Error('Expected :root block in tokens.css');
  const tokens = new Map<string, string>();
  for (const match of rootMatch[1].matchAll(/(--[a-z0-9-]+)\s*:\s*([^;]+);/g)) {
    tokens.set(match[1], match[2].trim());
  }
  return tokens;
}

function splitTopLevelArgs(input: string): string[] {
  const args: string[] = [];
  let depth = 0;
  let start = 0;
  for (let i = 0; i < input.length; i += 1) {
    const ch = input[i];
    if (ch === '(') depth += 1;
    else if (ch === ')') depth -= 1;
    else if (ch === ',' && depth === 0) {
      args.push(input.slice(start, i).trim());
      start = i + 1;
    }
  }
  args.push(input.slice(start).trim());
  return args;
}

function resolveColorValue(expr: string, tokens: Map<string, string>, theme: Theme): string {
  const value = expr.trim();
  if (/^#[0-9a-f]{6}$/i.test(value)) return value.toLowerCase();

  if (value.startsWith('light-dark(') && value.endsWith(')')) {
    const [lightExpr, darkExpr] = splitTopLevelArgs(value.slice('light-dark('.length, -1));
    return resolveColorValue(theme === 'light' ? lightExpr : darkExpr, tokens, theme);
  }

  if (value.startsWith('var(') && value.endsWith(')')) {
    const [name, fallback] = splitTopLevelArgs(value.slice('var('.length, -1));
    const resolved = tokens.get(name);
    if (resolved) return resolveColorValue(resolved, tokens, theme);
    if (fallback) return resolveColorValue(fallback, tokens, theme);
  }

  throw new Error(`Unable to resolve color token expression: ${expr}`);
}

function relativeLuminance(hex: string): number {
  const value = Number.parseInt(hex.slice(1), 16);
  const channels = [(value >> 16) & 255, (value >> 8) & 255, value & 255].map((channel) => {
    const srgb = channel / 255;
    return srgb <= 0.04045 ? srgb / 12.92 : ((srgb + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * channels[0] + 0.7152 * channels[1] + 0.0722 * channels[2];
}

function contrastRatio(a: string, b: string): number {
  const la = relativeLuminance(a);
  const lb = relativeLuminance(b);
  return (Math.max(la, lb) + 0.05) / (Math.min(la, lb) + 0.05);
}

describe('semantic border token contrast', () => {
  const tokens = parseRootTokens(tokensCss);

  for (const theme of ['light', 'dark'] as const) {
    const color = (name: string) => {
      const expr = tokens.get(name);
      if (!expr) throw new Error(`Missing token ${name}`);
      return resolveColorValue(expr, tokens, theme);
    };

    it(`meets WCAG 2.2 SC 1.4.11 contrast for control borders in ${theme} mode`, () => {
      const borderField = color('--border-field');
      const surface = color('--surface');
      const canvas = color('--canvas');
      const field = color('--field');
      const surfaceSubtle = color('--surface-subtle');

      expect(contrastRatio(borderField, surface)).toBeGreaterThanOrEqual(3.5);
      expect(contrastRatio(borderField, canvas)).toBeGreaterThanOrEqual(3.5);
      expect(contrastRatio(borderField, field)).toBeGreaterThanOrEqual(3.5);
      expect(contrastRatio(borderField, surfaceSubtle)).toBeGreaterThanOrEqual(3);
    });

    it(`meets WCAG 2.2 SC 1.4.11 contrast for selected segment and active control borders in ${theme} mode`, () => {
      const borderSelected = color('--border-selected');
      const surface = color('--surface');
      const field = color('--field');
      const surfaceSubtle = color('--surface-subtle');
      const surfaceSelected = color('--surface-selected');
      const surfaceHover = color('--surface-hover');

      expect(contrastRatio(borderSelected, surface)).toBeGreaterThanOrEqual(3);
      expect(contrastRatio(borderSelected, field)).toBeGreaterThanOrEqual(3);
      expect(contrastRatio(borderSelected, surfaceSubtle)).toBeGreaterThanOrEqual(3);
      expect(contrastRatio(borderSelected, surfaceSelected)).toBeGreaterThanOrEqual(3);
      expect(contrastRatio(borderSelected, surfaceHover)).toBeGreaterThanOrEqual(3);
    });

    it(`meets WCAG 2.2 SC 1.4.11 contrast for toggle switch track and knob in ${theme} mode`, () => {
      const borderField = color('--border-field');
      const surface = color('--surface');
      const surfaceSubtle = color('--surface-subtle');
      const foreground = color('--foreground');
      const foregroundMuted = color('--foreground-muted');

      expect(contrastRatio(borderField, surface)).toBeGreaterThanOrEqual(3);
      expect(contrastRatio(borderField, surfaceSubtle)).toBeGreaterThanOrEqual(3);
      expect(contrastRatio(foregroundMuted, surfaceSubtle)).toBeGreaterThanOrEqual(3);
      expect(contrastRatio(foregroundMuted, surface)).toBeGreaterThanOrEqual(3);
      expect(contrastRatio(foreground, surface)).toBeGreaterThanOrEqual(3);
    });

    it(`keeps focus indicator contrast at or above 3:1 in ${theme} mode`, () => {
      const focus = color('--focus');
      for (const surfaceToken of [
        '--canvas',
        '--surface',
        '--field',
        '--surface-subtle',
        '--surface-selected',
        '--surface-raised',
        '--surface-hover'
      ]) {
        expect(contrastRatio(focus, color(surfaceToken))).toBeGreaterThanOrEqual(3);
      }
    });

    it(`meets WCAG 2.2 SC 1.4.3 text contrast on --surface-hover in ${theme} mode`, () => {
      const surfaceHover = color('--surface-hover');
      expect(contrastRatio(color('--foreground'), surfaceHover)).toBeGreaterThanOrEqual(4.5);
      expect(contrastRatio(color('--foreground-muted'), surfaceHover)).toBeGreaterThanOrEqual(4.5);
    });
  }

  it('uses semantic control border tokens on secondary buttons, file inputs, and segmented radios', () => {
    expect(controlsCss).toMatch(/\.button-secondary\s*\{[^}]*border-color:\s*var\(--border-field\)/);
    expect(controlsCss).toMatch(
      /input\[type='file'\]::file-selector-button\s*\{[^}]*border:\s*1px solid var\(--border-field\)/
    );
    expect(segmentedSvelte).toMatch(/\.segmented-root\s*\{[^}]*border:\s*1px solid var\(--border-field\)/);
    expect(segmentedSvelte).toMatch(/input:checked \+ \.segment\s*\{[^}]*border-color:\s*var\(--border-selected\)/);
    expect(pricingSourcesSvelte).toMatch(
      /\.sync-field :global\(\.sync-select\)\s*\{[^}]*border:\s*1px solid var\(--border-field\)/
    );
    expect(switchSvelte).toMatch(
      /\.switch-track\s*\{[^}]*border:\s*1px solid var\(--border-field\)[^}]*background:\s*var\(--surface-subtle\)/
    );
    expect(switchSvelte).toMatch(/\.switch-knob\s*\{[^}]*background:\s*var\(--foreground-muted\)/);
    expect(switchSvelte).toMatch(/\.switch-track\.checked\s*\{[^}]*background:\s*var\(--foreground\)/);
    expect(switchSvelte).toMatch(/\.switch-track\.checked \.switch-knob\s*\{[^}]*background:\s*var\(--surface\)/);
    expect(configurationPanelSvelte).toMatch(/<SegmentedRadioGroup[\s\S]*label="Import format"/);
    expect(configurationPanelSvelte).not.toMatch(/\.format-toggle\b/);
    expect(modelTagInputSvelte).toMatch(/\.suggestion\s*\{[^}]*border:\s*1px solid var\(--border-field\)/);
  });

  it('uses semantic control border tokens and shared utilities across route slug, playground, batch tab, and workload chip controls', () => {
    expect(bulkRoutePublishPanelSvelte).toMatch(
      /\.slug-input\s*\{[^}]*border:\s*1px solid var\(--border-field\);[^}]*background:\s*var\(--field\);/s
    );
    expect(bulkRoutePublishPanelSvelte).toMatch(
      /\.slug-input:focus-visible\s*\{[^}]*border-color:\s*var\(--focus\);[^}]*outline:\s*2px solid var\(--focus\);/s
    );

    expect(playgroundPageSvelte).toMatch(
      /\.surface-select-inline\s*\{[^}]*border:\s*1px solid var\(--border-field\);[^}]*background:\s*var\(--surface\);/s
    );
    expect(playgroundPageSvelte).toMatch(
      /\.surface-select-inline:focus-within\s*\{[^}]*border-color:\s*var\(--focus\);[^}]*outline:\s*2px solid var\(--focus\);/s
    );

    expect(playgroundCompareViewSvelte).toMatch(
      /\.lane-route-input\s*\{[^}]*border:\s*1px solid var\(--border-field\);[^}]*background:\s*var\(--field\);/s
    );
    expect(playgroundCompareViewSvelte).toMatch(
      /\.lane-route-input:hover:where\(:not\(:disabled\)\)\s*\{[^}]*border-color:\s*var\(--border-selected\);/s
    );
    expect(playgroundCompareViewSvelte).toMatch(
      /\.lane-route-input:focus-visible\s*\{[^}]*border-color:\s*var\(--focus\);[^}]*outline:\s*2px solid var\(--focus\);/s
    );

    expect(controlsCss).toMatch(/\.tab-bar\s*\{[^}]*border-bottom:\s*1px solid var\(--border-hairline\);/s);
    expect(controlsCss).toMatch(
      /\.tab-btn\[aria-selected='true'\]\s*\{[^}]*border-color:\s*var\(--border-selected\);[^}]*background:\s*var\(--surface-selected\);/s
    );
    expect(controlsCss).toMatch(/\.tab-btn:focus-visible\s*\{[^}]*outline:\s*2px solid var\(--focus\);/s);
    expect(batchJobDetailSvelte).toContain('class="tab-bar"');
    expect(batchJobDetailSvelte).toContain('class="tab-btn"');
    const batchStyleBlock = batchJobDetailSvelte.match(/<style>([\s\S]*?)<\/style>/)?.[1] ?? '';
    expect(batchStyleBlock).not.toMatch(/\.tab-bar\b|\.tab-btn\b/);

    expect(controlsCss).toMatch(
      /\.control-chip\s*\{[^}]*border:\s*1px solid var\(--border-field\);[^}]*background:\s*var\(--surface-subtle\);/s
    );
    expect(controlsCss).toMatch(
      /\.control-chip:hover:not\(:disabled,\s*\[aria-disabled='true'\]\)\s*\{[^}]*border-color:\s*var\(--border-selected\);/s
    );
    expect(controlsCss).toMatch(/\.control-chip:focus-visible\s*\{[^}]*outline:\s*2px solid var\(--focus\);/s);
    expect(workloadMappingEditorSvelte).toContain('class="control-chip claim-preset-chip"');
    const workloadStyleBlock = workloadMappingEditorSvelte.match(/<style>([\s\S]*?)<\/style>/)?.[1] ?? '';
    expect(workloadStyleBlock).not.toMatch(/\.claim-preset-chip\s*\{[^}]*border:/s);
    expect(workloadStyleBlock).not.toMatch(/\.claim-preset-chip:hover/);
  });

  it('preserves forced-colors and focus-visible overrides', () => {
    expect(baseCss).toMatch(/@media \(forced-colors: active\)\s*\{[\s\S]*--border-selected:\s*Highlight;/);
    expect(controlsCss).toMatch(/@media \(forced-colors: active\)\s*\{[\s\S]*border-color:\s*ButtonText;/);
    expect(controlsCss).toMatch(
      /@media \(forced-colors: active\)\s*\{[\s\S]*\.tab-btn\[aria-selected='true'\]\s*\{[^}]*border:\s*2px solid Highlight;/
    );
    expect(controlsCss).toMatch(
      /@media \(forced-colors: active\)\s*\{[\s\S]*\.control-chip\s*\{[^}]*border-color:\s*ButtonText;/
    );
    expect(playgroundPageSvelte).toMatch(
      /@media \(forced-colors: active\)\s*\{[\s\S]*\.surface-select-inline\s*\{[^}]*border-color:\s*ButtonText;[\s\S]*\.surface-select-inline:focus-within\s*\{[^}]*border-color:\s*Highlight;[^}]*outline:\s*2px solid Highlight;/
    );
    expect(segmentedSvelte).toMatch(/input:focus-visible \+ \.segment\s*\{[^}]*outline:\s*2px solid var\(--focus\)/);
    expect(segmentedSvelte).toMatch(/@media \(forced-colors: active\)\s*\{[\s\S]*border:\s*2px solid Highlight;/);
    expect(switchSvelte).toMatch(
      /@media \(forced-colors: active\)\s*\{[\s\S]*\.switch-track\.checked\s*\{[^}]*border-color:\s*Highlight;/
    );
    for (const source of [accountEnrollmentSvelte, configurationPanelSvelte]) {
      expect(source).toMatch(/<label class="[^"]*file-trigger[^"]*"[^>]*>[\s\S]*?<input[^>]*type="file"/);
      expect(source).not.toMatch(/\.file-trigger:has|\.file-trigger:focus-within\s*\{[^}]*outline:/);
    }
    expect(controlsCss).toMatch(
      /\.file-trigger:has\(input:disabled\)\s*\{[^}]*cursor: not-allowed;[^}]*opacity: 0\.45;/
    );
    expect(controlsCss).toMatch(
      /\.file-trigger:has\(input:focus-visible\)\s*\{[^}]*outline:\s*2px solid var\(--focus\);[^}]*outline-offset:\s*2px;/
    );
    expect(controlsCss).toMatch(
      /@supports not selector\(:has\(\*\)\)\s*\{[\s\S]*\.file-trigger:focus-within\s*\{[^}]*outline:\s*2px solid var\(--focus\);[^}]*outline-offset:\s*2px;/
    );
    expect(controlsCss).toMatch(
      /@media \(forced-colors: active\)\s*\{[\s\S]*\.file-trigger:has\(input:focus-visible\),[\s\S]*\.file-trigger:focus-within\s*\{[^}]*outline:\s*2px solid Highlight;/
    );
  });
});

describe('minimum target size token and hit-area utilities', () => {
  const tokens = parseRootTokens(tokensCss);
  const apiKeyTableSvelte = readFileSync(
    new URL('../lib/features/access/api-keys/ApiKeyTable.svelte', import.meta.url),
    'utf8'
  );
  const membersPanelSvelte = readFileSync(
    new URL('../lib/features/identity/users/MembersPanel.svelte', import.meta.url),
    'utf8'
  );
  const entityPickerSvelte = readFileSync(new URL('../lib/components/EntityPicker.svelte', import.meta.url), 'utf8');
  const modelTagInputSvelte = readFileSync(
    new URL('../lib/features/code-mode/ModelTagInput.svelte', import.meta.url),
    'utf8'
  );
  const guardrailDialogSvelte = readFileSync(
    new URL('../lib/features/guardrails/GuardrailDefinitionDialog.svelte', import.meta.url),
    'utf8'
  );
  const switchSvelte = readFileSync(new URL('../lib/components/Switch.svelte', import.meta.url), 'utf8');
  const appShellSvelte = readFileSync(new URL('../lib/shell/AppShell.svelte', import.meta.url), 'utf8');
  const toasterSvelte = readFileSync(new URL('../lib/components/Toaster.svelte', import.meta.url), 'utf8');
  const requestFactsSvelte = readFileSync(
    new URL('../lib/features/usage/history/RequestFacts.svelte', import.meta.url),
    'utf8'
  );

  it('defines --target-min as 1.5rem (24px) in :root', () => {
    expect(tokens.get('--target-min')).toBe('1.5rem');
  });

  it('provides reusable target-min, target-hit-area, and check-target utilities and 24px search cancel buttons', () => {
    expect(controlsCss).toMatch(
      /\.target-min\s*\{[^}]*min-width:\s*var\(--target-min\);[^}]*min-height:\s*var\(--target-min\);/
    );
    expect(controlsCss).toMatch(
      /\.target-hit-area::after\s*\{[^}]*width:\s*max\(100%,\s*var\(--target-min\)\);[^}]*height:\s*max\(100%,\s*var\(--target-min\)\);/
    );
    expect(controlsCss).toMatch(
      /\.check-target\s*\{[^}]*min-width:\s*var\(--target-min\);[^}]*min-height:\s*var\(--target-min\);/
    );
    expect(controlsCss).toMatch(
      /input\[type='search'\]::-webkit-search-cancel-button\s*\{[^}]*width:\s*var\(--target-min\);[^}]*height:\s*var\(--target-min\);[^}]*center \/ 1rem 1rem no-repeat;/
    );
  });

  it('applies 24px target sizing across table checkboxes, chips, switches, breadcrumbs, and toast actions', () => {
    expect(apiKeyTableSvelte.match(/class="check-target"/g)).toHaveLength(2);
    expect(membersPanelSvelte.match(/class="check-target"/g)).toHaveLength(2);
    expect(entityPickerSvelte).toContain('class="chip-remove target-hit-area"');
    expect(modelTagInputSvelte).toContain('class="chip-remove target-hit-area"');
    expect(guardrailDialogSvelte).toContain('class="chip-remove target-hit-area"');
    expect(entityPickerSvelte).toMatch(
      /\.picker-link\s*\{[^}]*min-width:\s*var\(--target-min\);[^}]*min-height:\s*var\(--target-min\);/
    );
    expect(switchSvelte).toMatch(/\.switch-track\s*\{[^}]*height:\s*var\(--target-min\);/);
    expect(appShellSvelte).toMatch(
      /\.crumbs a\s*\{[^}]*min-width:\s*var\(--target-min\);[^}]*min-height:\s*var\(--target-min\);/
    );
    expect(toasterSvelte).toMatch(
      /\.toast-action\s*\{[^}]*min-width:\s*var\(--target-min\);[^}]*min-height:\s*var\(--target-min\);/
    );
    expect(requestFactsSvelte).toMatch(/\.id-meta\s*\{[^}]*gap:\s*var\(--space-tight\);/);
    expect(requestFactsSvelte).toMatch(
      /\.id-meta a\s*\{[^}]*display:\s*inline-flex;[^}]*align-items:\s*center;[^}]*min-width:\s*var\(--target-min\);[^}]*min-height:\s*var\(--target-min\);/
    );
  });
});

describe('playground alignment, compare ellipsis, and elevated sticky card bars', () => {
  const tokens = parseRootTokens(tokensCss);
  const playgroundPageSvelte = readFileSync(
    new URL('../lib/features/playground/PlaygroundPage.svelte', import.meta.url),
    'utf8'
  );
  const playgroundComposerSvelte = readFileSync(
    new URL('../lib/features/playground/PlaygroundComposer.svelte', import.meta.url),
    'utf8'
  );
  const playgroundCompareViewSvelte = readFileSync(
    new URL('../lib/features/playground/PlaygroundCompareView.svelte', import.meta.url),
    'utf8'
  );

  it('defines a light-dark upward elevation shadow token for sticky card bars', () => {
    const shadow = tokens.get('--shadow-sticky-bar');
    expect(shadow).toBeDefined();
    expect(shadow).toMatch(/^0 -\d+px \d+px -\d+px light-dark\(/);
  });

  it('bleeds .card .form-actions.is-sticky across card padding with elevation shadow without altering dialog sticky bars', () => {
    expect(controlsCss).toMatch(
      /\.card \.form-actions\.is-sticky\s*\{[^}]*margin-inline:\s*calc\(-1 \* var\(--pad-card\)\);[^}]*margin-bottom:\s*calc\(-1 \* var\(--pad-card\)\);[^}]*padding:\s*0\.75rem var\(--pad-card\);[^}]*border-radius:\s*0 0 calc\(var\(--radius-card\) - 1px\) calc\(var\(--radius-card\) - 1px\);[^}]*background:\s*var\(--surface\);[^}]*box-shadow:\s*var\(--shadow-sticky-bar\);/
    );
    expect(controlsCss).toMatch(
      /dialog \.form-actions\.is-sticky\s*\{[^}]*bottom:\s*-1\.5rem;[^}]*background:\s*var\(--surface-raised\);/
    );
  });

  it('hides Playground mode legend visually, subgrid-aligns params-grid, docks the composer footer, and truncates compare route inputs with title', () => {
    expect(playgroundPageSvelte).toMatch(/<SegmentedRadioGroup[\s\S]*label="Playground mode"[\s\S]*hideLabel/);
    expect(playgroundComposerSvelte).toMatch(
      /\.params-grid > :global\(\.form-field\)\s*\{[^}]*grid-template-rows:\s*subgrid;[^}]*grid-row:\s*span 3;[^}]*align-items:\s*start;/
    );
    expect(playgroundComposerSvelte).not.toMatch(/<FormActions[^>]*\bsticky\b/);
    expect(playgroundComposerSvelte).toMatch(
      /@media \(max-width: 40rem\),\s*\(hover: none\)\s*\{[\s\S]*\.shortcut-hint\s*\{[^}]*display:\s*none;/
    );
    expect(segmentedSvelte).toMatch(/\.segmented-root\s*\{[^}]*flex-wrap:\s*nowrap;[^}]*overflow-x:\s*auto;/);
    expect(segmentedSvelte).toMatch(
      /@media \(max-width: 40rem\)\s*\{[\s\S]*\.segmented-root:where\(:not\(\.icons-only\)\)\s*\{[^}]*display:\s*flex;[^}]*width:\s*100%;[^}]*flex-wrap:\s*wrap;[^}]*overflow-x:\s*visible;/
    );
    expect(segmentedSvelte).toMatch(
      /@media \(max-width: 40rem\)\s*\{[\s\S]*\.segmented-root:where\(:not\(\.icons-only\)\)\s+\.segment\s*\{[^}]*white-space:\s*normal;[^}]*text-align:\s*center;/
    );
    expect(playgroundCompareViewSvelte).toMatch(
      /<input[\s\S]*class="lane-route-input mono"[\s\S]*title=\{lane\.model \|\| undefined\}/
    );
    expect(playgroundCompareViewSvelte).toMatch(
      /\.lane-route-input\s*\{[^}]*overflow:\s*hidden;[^}]*text-overflow:\s*ellipsis;[^}]*white-space:\s*nowrap;/
    );
  });

  it('offsets the desktop sticky Playground composer below the visible topbar and collapses the offset when bare', () => {
    const appShellSvelte = readFileSync(new URL('../lib/shell/AppShell.svelte', import.meta.url), 'utf8');
    expect(tokens.get('--topbar-height')).toBe('3rem');
    expect(appShellSvelte).toMatch(/\.topbar\s*\{[^}]*min-height:\s*var\(--topbar-height\);/s);
    expect(appShellSvelte).toMatch(
      /@media \(min-width: 64\.001rem\)\s*\{[^}]*\.column:has\(> \.topbar\.bare\)\s*\{[^}]*--topbar-height:\s*0rem;/s
    );
    expect(playgroundPageSvelte).toMatch(
      /@media \(min-width: 64\.001rem\)\s*\{[^}]*\.playground-grid > :global\(\.composer\)\s*\{[^}]*position:\s*sticky;[^}]*top:\s*calc\(var\(--topbar-height, 3rem\) \+ 1\.5rem\);[^}]*max-height:\s*max\(20rem, calc\(100dvh - 10\.5rem\)\);/s
    );
  });
});

describe('shared active-option focus outline utility', () => {
  const entityPickerSvelte = readFileSync(new URL('../lib/components/EntityPicker.svelte', import.meta.url), 'utf8');
  const commandPaletteSvelte = readFileSync(new URL('../lib/shell/CommandPalette.svelte', import.meta.url), 'utf8');

  it('defines .active-option in controls.css with --surface-hover and a 2px inset --focus outline', () => {
    expect(controlsCss).toMatch(
      /\.active-option\s*\{[^}]*background:\s*var\(--surface-hover\);[^}]*outline:\s*2px solid var\(--focus\);[^}]*outline-offset:\s*-2px;/
    );
    expect(baseCss).toMatch(/@media \(forced-colors: active\)\s*\{[\s\S]*--focus:\s*Highlight;/);
  });

  it('applies .active-option in EntityPicker and CommandPalette without local color-mix or duplicate forced-colors overrides', () => {
    expect(entityPickerSvelte).toContain('class:active-option={index === activeIndex}');
    expect(entityPickerSvelte).not.toMatch(/@media \(forced-colors: active\)\s*\{[\s\S]*\.picker-option\.is-active/);

    expect(commandPaletteSvelte).toContain('class:active-option={entry === selected}');
    expect(commandPaletteSvelte).not.toMatch(/\.option\.selected\s*\{[^}]*color-mix\(/);
    expect(commandPaletteSvelte).not.toMatch(/@media \(forced-colors: active\)\s*\{[\s\S]*\.option\.selected/);
  });
});

describe('sticky header and bulk bar scroll-padding tokens and rules', () => {
  const tokens = parseRootTokens(tokensCss);
  const bulkActionBarSvelte = readFileSync(new URL('../lib/components/BulkActionBar.svelte', import.meta.url), 'utf8');
  const apiKeyInventorySvelte = readFileSync(
    new URL('../lib/features/access/api-keys/ApiKeyInventory.svelte', import.meta.url),
    'utf8'
  );
  const membersPanelSvelte = readFileSync(
    new URL('../lib/features/identity/users/MembersPanel.svelte', import.meta.url),
    'utf8'
  );
  const modelInventoryWorkspaceSvelte = readFileSync(
    new URL('../lib/features/providers/provider-models/ModelInventoryWorkspace.svelte', import.meta.url),
    'utf8'
  );
  const requestResultsListSvelte = readFileSync(
    new URL('../lib/features/usage/history/RequestResultsList.svelte', import.meta.url),
    'utf8'
  );
  const historyResultsShellSvelte = readFileSync(
    new URL('../lib/features/usage/history/HistoryResultsShell.svelte', import.meta.url),
    'utf8'
  );
  const bulkRoutePublishPanelSvelte = readFileSync(
    new URL('../lib/features/routes/BulkRoutePublishPanel.svelte', import.meta.url),
    'utf8'
  );

  it('defines shared scroll-padding tokens for sticky actions, bulk bars, and table headers', () => {
    expect(tokens.get('--scroll-padding-sticky-actions')).toBe('5.5rem');
    expect(tokens.get('--scroll-padding-sticky-bulk-bar')).toBe('12rem');
    expect(tokens.get('--scroll-padding-sticky-table-header')).toBe('3.5rem');
  });

  it('expands html scroll-padding-top whenever a sticky bulk bar is rendered', () => {
    expect(baseCss).toMatch(
      /html:has\(\.bulk-bar\)\s*\{[^}]*scroll-padding-top:\s*var\(--scroll-padding-sticky-bulk-bar\);/s
    );
  });

  it('standardizes sticky bulk bars through BulkActionBar and shared controls.css rules', () => {
    expect(controlsCss).toMatch(/\.bulk-bar\s*\{[^}]*position:\s*sticky;[^}]*top:\s*4rem;/s);
    expect(controlsCss).toMatch(/\.bulk-bar\s*>\s*\.bulk-actions\s*\{/s);
    expect(bulkActionBarSvelte).toContain('class="bulk-bar"');
    expect(bulkActionBarSvelte).toContain('class="bulk-actions"');
    expect(apiKeyInventorySvelte).toContain('<BulkActionBar');
    expect(apiKeyInventorySvelte).not.toMatch(/\.bulk-bar-wrapper\s*\{/);
    expect(membersPanelSvelte).toContain('<BulkActionBar');
    expect(membersPanelSvelte).not.toMatch(/\.bulk-actions\s*\{/);
    expect(modelInventoryWorkspaceSvelte).toContain('<BulkActionBar');
    expect(modelInventoryWorkspaceSvelte).not.toMatch(/\.bulk-action-bar\s*\{/);
    expect(modelInventoryWorkspaceSvelte).not.toMatch(/\.bulk-actions\s*\{/);
  });

  it('standardizes request log live refresh controls through LiveRefreshControl', () => {
    expect(requestResultsListSvelte).toContain('<HistoryResultsShell');
    expect(requestResultsListSvelte).not.toContain('<SegmentedRadioGroup');
    expect(requestResultsListSvelte).not.toMatch(/\.poll-paused\s*\{/);
    expect(historyResultsShellSvelte).toContain('<LiveRefreshControl');
    expect(historyResultsShellSvelte).not.toContain('<SegmentedRadioGroup');
    expect(historyResultsShellSvelte).not.toMatch(/\.poll-paused\s*\{/);
  });

  it('applies sticky table header scroll-padding-top to BulkRoutePublishPanel preview container', () => {
    expect(bulkRoutePublishPanelSvelte).toMatch(
      /\.preview-table-wrap\s*\{[^}]*scroll-padding-top:\s*var\(--scroll-padding-sticky-table-header\);/s
    );
  });
});

describe('responsive OIDC role mapping rows and sticky bar clearance', () => {
  const oidcConfigurationPanelSvelte = readFileSync(
    new URL('../lib/features/identity/oidc/OidcConfigurationPanel.svelte', import.meta.url),
    'utf8'
  );
  const roleMappingListFieldSvelte = readFileSync(
    new URL('../lib/features/identity/RoleMappingListField.svelte', import.meta.url),
    'utf8'
  );

  it('balances .oidc-grid into equal columns, spans .full children, and stacks at 75rem', () => {
    expect(oidcConfigurationPanelSvelte).toMatch(
      /\.oidc-grid\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\)\s+minmax\(0,\s*1fr\);/s
    );
    expect(oidcConfigurationPanelSvelte).toMatch(
      /\.oidc-grid\s*>\s*:global\(\.full\),\s*\.oidc-grid\s*>\s*:global\(\.form-actions\)\s*\{[^}]*grid-column:\s*1\s*\/\s*-1;/s
    );
    expect(oidcConfigurationPanelSvelte).toMatch(
      /@media\s*\(max-width:\s*75rem\)\s*\{[\s\S]*\.oidc-grid\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);/s
    );
    expect(oidcConfigurationPanelSvelte).not.toMatch(/@media\s*\(max-width:\s*64rem\)/);
  });

  it('adds elevation shadow, border, and clearance to the OIDC sticky form-actions bar', () => {
    expect(oidcConfigurationPanelSvelte).toMatch(
      /\.oidc-grid\s*>\s*:global\(\.form-actions\.is-sticky\)\s*\{[^}]*margin-top:\s*var\(--space-section\);[^}]*border-top:\s*1px solid var\(--border\);[^}]*box-shadow:\s*var\(--shadow-sticky-bar\);/s
    );
  });

  it('uses an inline-size container query below 30rem in RoleMappingListField', () => {
    expect(roleMappingListFieldSvelte).toMatch(/\.role-mapping-section\s*\{[^}]*container-type:\s*inline-size;/s);
    expect(roleMappingListFieldSvelte).toMatch(
      /@container\s*\(max-width:\s*30rem\)\s*\{[\s\S]*\.mapping-row\s*\{[^}]*grid-template-columns:\s*minmax\(7\.25rem,\s*auto\)\s+minmax\(0,\s*1fr\);[\s\S]*\.claim-input\s*\{[^}]*grid-column:\s*1\s*\/\s*-1;/s
    );
    expect(roleMappingListFieldSvelte).not.toMatch(/@media\s*\(max-width:\s*36rem\)/);
  });
});

describe('unit-adorned form field control styles', () => {
  it('keeps unit wrapper hover specificity below focus-visible and aria-invalid states and stretches the inner input', () => {
    expect(controlsCss).toMatch(
      /\.form-field-control\.has-unit:hover:where\(:not\(:has\(> input:disabled\)\)\)\s*\{[^}]*border-color:\s*var\(--foreground-subtle\);/
    );
    expect(controlsCss).toMatch(
      /\.form-field-control\.has-unit:has\(> input:focus-visible\)\s*\{[^}]*border-color:\s*var\(--focus\);/
    );
    expect(controlsCss).toMatch(
      /\.form-field-control\.has-unit:has\(> input\[aria-invalid='true'\]\)\s*\{[^}]*border-color:\s*var\(--danger\);/
    );
    expect(controlsCss).toMatch(/\.form-field-control\.has-unit > input\s*\{[^}]*align-self:\s*stretch;/);
  });
});

describe('prompt panel semantic tokens and primitives', () => {
  const tokens = parseRootTokens(tokensCss);
  const splitPanelSvelte = readFileSync(
    new URL('../lib/features/agents/publications/PromptLabelSplitPanel.svelte', import.meta.url),
    'utf8'
  );
  const evalPanelSvelte = readFileSync(
    new URL('../lib/features/agents/publications/PromptEvalPanel.svelte', import.meta.url),
    'utf8'
  );

  for (const theme of ['light', 'dark'] as const) {
    const color = (name: string) => {
      const expr = tokens.get(name);
      if (!expr) throw new Error(`Missing token ${name}`);
      return resolveColorValue(expr, tokens, theme);
    };

    it(`meets WCAG 2.2 contrast for secondary split segment tokens in ${theme} mode`, () => {
      const bg = color('--split-secondary');
      const fg = color('--split-secondary-foreground');
      expect(contrastRatio(fg, bg)).toBeGreaterThanOrEqual(4.5);
      expect(contrastRatio(bg, color('--surface'))).toBeGreaterThanOrEqual(3);
      expect(contrastRatio(bg, color('--surface-subtle'))).toBeGreaterThanOrEqual(3);
    });
  }

  it('uses shared primitives and design tokens with no hardcoded hex colors or literal border radii in prompt panels', () => {
    expect(splitPanelSvelte).toContain('<SegmentedRadioGroup');
    expect(splitPanelSvelte).toContain('<InputField');
    expect(splitPanelSvelte).not.toMatch(/\.tab-btn\b/);

    for (const source of [splitPanelSvelte, evalPanelSvelte]) {
      const styleBlock = source.match(/<style>([\s\S]*?)<\/style>/)?.[1] ?? '';
      expect(styleBlock).not.toMatch(/#[0-9a-f]{3,8}\b/i);
      expect(styleBlock).not.toMatch(/border-radius:\s*\d/);
    }
  });
});

describe('bounded mobile card grids and narrow-screen segmented wrapping', () => {
  it('bounds .stack-card and narrow-viewport single-column grids with minmax(0, 1fr)', () => {
    expect(surfacesCss).toMatch(/\.stack-card\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);/s);
    expect(surfacesCss).toMatch(
      /@media \(max-width: 40rem\)\s*\{[\s\S]*\.form-card,\s*\.form-card fieldset,\s*\.metric-grid,\s*\.fact-grid-4\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);/s
    );
    expect(surfacesCss).toMatch(
      /@media \(max-width: 40rem\)\s*\{[\s\S]*\.detail-list\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);/s
    );
    expect(configurationPanelSvelte).toMatch(/\.import-header\s*\{[^}]*min-width:\s*0;/s);
  });

  it('keeps icons-only segmented groups excluded from narrow-viewport wrapping while preserving coarse touch height', () => {
    expect(segmentedSvelte).toContain('class:icons-only={iconsOnly}');
    expect(segmentedSvelte).toMatch(
      /@media \(pointer: coarse\)\s*\{[\s\S]*\.segment\s*\{[^}]*min-width:\s*var\(--control-height-touch\);[^}]*min-height:\s*var\(--control-height-touch\);/s
    );
  });
});

describe('shared requests-link utility', () => {
  const responseCacheSummarySvelte = readFileSync(
    new URL('../lib/features/usage/reports/ResponseCacheSummary.svelte', import.meta.url),
    'utf8'
  );
  const usageReportSvelte = readFileSync(
    new URL('../lib/features/usage/reports/UsageReport.svelte', import.meta.url),
    'utf8'
  );
  const usageChartTableSvelte = readFileSync(
    new URL('../lib/features/usage/reports/UsageChartTable.svelte', import.meta.url),
    'utf8'
  );
  const providerHealthPanelSvelte = readFileSync(
    new URL('../lib/features/health/ProviderHealthPanel.svelte', import.meta.url),
    'utf8'
  );

  it('defines .requests-link and its hover rule in controls.css', () => {
    expect(controlsCss).toMatch(
      /\.requests-link\s*\{[^}]*color:\s*var\(--foreground-muted\);[^}]*font-size:\s*var\(--text-control-sm\);[^}]*font-weight:\s*500;[^}]*text-decoration:\s*underline;[^}]*text-decoration-color:\s*var\(--border-strong\);[^}]*text-underline-offset:\s*3px;[^}]*white-space:\s*nowrap;/s
    );
    expect(controlsCss).toMatch(
      /@media \(hover: hover\)\s*\{[\s\S]*\.requests-link:hover\s*\{[^}]*color:\s*var\(--foreground\);[^}]*text-decoration-color:\s*currentColor;/s
    );
  });

  it('reuses shared .requests-link in usage reports and limits ProviderHealthPanel to footer alignment', () => {
    for (const source of [responseCacheSummarySvelte, usageReportSvelte, usageChartTableSvelte]) {
      expect(source).toContain('class="requests-link"');
      const styleBlock = source.match(/<style>([\s\S]*?)<\/style>/)?.[1] ?? '';
      expect(styleBlock).not.toMatch(/\.requests-link\b/);
    }

    expect(usageChartTableSvelte).not.toContain('<style>');

    expect(providerHealthPanelSvelte).toContain('class="requests-link"');
    const healthStyleBlock = providerHealthPanelSvelte.match(/<style>([\s\S]*?)<\/style>/)?.[1] ?? '';
    expect(healthStyleBlock).toMatch(
      /\.requests-link\s*\{\s*display:\s*inline-flex;\s*min-height:\s*var\(--control-height-sm\);\s*align-items:\s*center;\s*\}/s
    );
    expect(healthStyleBlock).not.toMatch(/\.requests-link:hover/);
    expect(healthStyleBlock).toMatch(/\.provider-link:hover\s*\{/);
  });
});

it('draws the shared focus ring around the complete wildcard model input', () => {
  const composer = readFileSync(
    new URL('../lib/features/playground/PlaygroundComposer.svelte', import.meta.url),
    'utf8'
  );
  expect(composer).toMatch(
    /\.wildcard-suffix-input-row:focus-within\s*\{[^}]*border-color: var\(--focus\);[^}]*outline: 2px solid var\(--focus\);/
  );
});

it('keeps icon and text popovers and linked entities at the minimum target size', () => {
  const popover = readFileSync(new URL('../lib/components/InfoPopover.svelte', import.meta.url), 'utf8');
  const entity = readFileSync(new URL('../lib/components/EntityLink.svelte', import.meta.url), 'utf8');
  for (const source of [popover, entity]) {
    expect(source).toMatch(
      /\.(?:info-popover-trigger|entity-link)\s*\{[^}]*min-width: var\(--target-min\);[^}]*min-height: var\(--target-min\);/
    );
  }
  expect(popover).toMatch(
    /\.info-popover-icon-trigger\s*\{[^}]*width: var\(--target-min\);[^}]*height: var\(--target-min\);/
  );
});
