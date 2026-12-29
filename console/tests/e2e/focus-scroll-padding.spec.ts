import type { Locator, Page } from '@playwright/test';
import { expect, test } from './journey';

async function expectDialogFocusUnobscured(page: Page, dialog: Locator) {
  await expect(dialog).toBeVisible();
  const overflows = await dialog.evaluate((el) => {
    const content = el.querySelector<HTMLElement>('.content');
    return !!content && content.scrollHeight > content.clientHeight;
  });
  expect(overflows).toBe(true);

  await dialog.locator('.content input, .content select, .content textarea').first().focus();

  const inspectActive = () =>
    dialog.evaluate((el) => {
      const active = document.activeElement;
      const content = el.querySelector<HTMLElement>('.content');
      const sticky = el.querySelector<HTMLElement>('.form-actions.is-sticky');
      if (!active || !content || !sticky || !content.contains(active)) return { outside: true as const };
      const inSticky = sticky.contains(active);
      const activeRect = active.getBoundingClientRect();
      const stickyRect = sticky.getBoundingClientRect();
      return {
        outside: false as const,
        inSticky,
        activeBottom: Math.round(activeRect.bottom),
        stickyTop: Math.round(stickyRect.top)
      };
    });

  let checked = 0;
  for (let step = 0; step < 40; step++) {
    const state = await inspectActive();
    if (state.outside) break;
    if (state.inSticky) break;
    checked++;
    expect(state.activeBottom).toBeLessThanOrEqual(state.stickyTop);
    await page.keyboard.press('Tab');
  }

  for (let step = 0; step < 40; step++) {
    await page.keyboard.press('Shift+Tab');
    const state = await inspectActive();
    if (state.outside) break;
    if (!state.inSticky) {
      checked++;
      expect(state.activeBottom).toBeLessThanOrEqual(state.stickyTop);
    }
  }

  expect(checked).toBeGreaterThan(0);
}

test('sticky dialog actions do not obscure focused controls during keyboard navigation', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 520 });

  await page.goto('/guardrails/checks');
  await page.locator('.toolbar .page-actions').getByRole('button', { name: 'New check' }).click();
  await expectDialogFocusUnobscured(page, page.getByRole('dialog', { name: 'New check' }));

  await page.goto('/guardrails/policies');
  await page.locator('.toolbar .page-actions').getByRole('button', { name: 'New policy' }).click();
  const policyDialog = page.getByRole('dialog', { name: 'New policy' });
  const addGuardrail = policyDialog.getByRole('button', { name: 'Add guardrail' });
  await addGuardrail.click();
  await addGuardrail.click();
  await addGuardrail.click();
  await expectDialogFocusUnobscured(page, policyDialog);
});

test('sticky first table column does not obscure focused controls in narrow viewports', async ({ page }) => {
  for (const width of [375, 640]) {
    await page.setViewportSize({ width, height: 800 });
    await page.goto('/models');

    const shell = page.locator('.table-shell').first();
    await expect(shell.locator('tbody tr').first()).toBeVisible();

    const overflows = await shell.evaluate((el) => el.scrollWidth > el.clientWidth);
    expect(overflows).toBe(true);

    const inspectRowFocus = () =>
      shell.evaluate((el) => {
        const active = document.activeElement;
        const firstCell = el.querySelector<HTMLElement>('tbody tr:first-child td:first-child');
        if (!active || !firstCell || !el.contains(active)) return { outside: true as const };
        const activeRect = active.getBoundingClientRect();
        const stickyRect = firstCell.getBoundingClientRect();
        return {
          outside: false as const,
          inFirstCol: firstCell.contains(active),
          activeLeft: Math.round(activeRect.left),
          stickyRight: Math.round(stickyRect.right)
        };
      });

    await shell.locator('tbody tr:first-child td:not(:first-child) a').first().focus();

    let checked = 0;
    for (let step = 0; step < 4; step++) {
      if (step > 0) await page.keyboard.press('Tab');
      const state = await inspectRowFocus();
      if (!state.outside && !state.inFirstCol) {
        checked++;
        expect(state.activeLeft).toBeGreaterThanOrEqual(state.stickyRight);
      }
    }

    for (let step = 0; step < 3; step++) {
      await page.keyboard.press('Shift+Tab');
      const state = await inspectRowFocus();
      if (!state.outside && !state.inFirstCol) {
        checked++;
        expect(state.activeLeft).toBeGreaterThanOrEqual(state.stickyRight);
      }
    }

    expect(checked).toBeGreaterThan(0);
  }

  await page.setViewportSize({ width: 375, height: 800 });
  await page.goto('/providers');
  const providerTable = page.locator('.table-shell').first();
  await expect(providerTable).toBeVisible();
  await expect(providerTable.locator('tbody tr').first()).toBeVisible();
  const providerPadding = await providerTable.evaluate((el) => getComputedStyle(el).scrollPaddingInlineStart);
  expect(providerPadding).toBe('168.75px');
  const providerLayout = await providerTable.evaluate((el) => {
    const firstCell = el.querySelector<HTMLElement>('tbody tr:first-child td:first-child');
    return {
      overflows: el.scrollWidth > el.clientWidth,
      firstColumnWidth: firstCell ? Math.round(firstCell.getBoundingClientRect().width) : 0
    };
  });
  expect(providerLayout.overflows).toBe(true);
  expect(providerLayout.firstColumnWidth).toBeGreaterThanOrEqual(160);
});
