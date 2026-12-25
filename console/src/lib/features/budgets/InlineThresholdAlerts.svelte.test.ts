import { mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished } from 'vitest';
import InlineThresholdAlerts from './InlineThresholdAlerts.svelte';

describe('InlineThresholdAlerts', () => {
  it('renders a semantic section landmark labelled by the Threshold alerts heading', () => {
    const target = document.createElement('div');
    const component = mount(InlineThresholdAlerts, {
      target,
      props: {
        rows: [],
        destinations: [{ id: 'dest-1', name: 'Ops Slack', kind: 'slack', scope: 'org', enabled: true } as never]
      }
    });
    onTestFinished(() => unmount(component));

    const section = target.querySelector('section.inline-alerts');
    expect(section).not.toBeNull();
    expect(target.querySelector('div.inline-alerts')).toBeNull();

    const labelledBy = section?.getAttribute('aria-labelledby');
    expect(labelledBy).toBeTruthy();
    const heading = labelledBy ? target.querySelector(`#${CSS.escape(labelledBy)}`) : null;
    expect(heading?.tagName).toBe('H3');
    expect(heading?.textContent?.trim()).toBe('Threshold alerts');
  });
});
