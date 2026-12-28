import type { Page } from '@playwright/test';
import { expect, test } from './journey';

const PROJECT_NAME = 'table-link-guardrails-project';
const LONG_CHECK_NAME = 'table-link-check-unbroken-identifier-0123456789abcdef0123456789';
const LONG_POLICY_NAME = 'table-link-policy-unbroken-identifier-0123456789abcdef0123456789';

async function expectTableLinkAlignment(page: Page, path: string, itemName: string) {
  for (const viewport of [
    { name: 'desktop', width: 1280, height: 800, expectMobileSticky: false },
    { name: 'mobile', width: 375, height: 800, expectMobileSticky: true }
  ]) {
    await page.setViewportSize({ width: viewport.width, height: viewport.height });
    await page.goto(path);

    const table = page.locator('.table-shell .data-table').first();
    const button = table.locator('tbody td:first-child button.table-link', { hasText: itemName }).first();
    await expect(button).toBeVisible();

    const metrics = await button.evaluate((el) => {
      const cell = el.closest('td');
      const tableEl = el.closest('table');
      const header = tableEl?.querySelector<HTMLElement>('thead th:first-child');
      if (!cell || !header) {
        throw new Error('Expected button.table-link inside a data table with a header');
      }

      const buttonStyle = getComputedStyle(el);
      const cellStyle = getComputedStyle(cell);
      const headerStyle = getComputedStyle(header);
      const buttonRect = el.getBoundingClientRect();
      const cellRect = cell.getBoundingClientRect();
      const headerRect = header.getBoundingClientRect();

      return {
        textAlign: buttonStyle.textAlign,
        paddingLeft: buttonStyle.paddingLeft,
        paddingRight: buttonStyle.paddingRight,
        overflowWrap: buttonStyle.overflowWrap,
        cellPosition: cellStyle.position,
        buttonLeft: buttonRect.left,
        buttonRight: buttonRect.right,
        buttonScrollWidth: el.scrollWidth,
        buttonClientWidth: el.clientWidth,
        cellContentLeft: cellRect.left + parseFloat(cellStyle.paddingLeft),
        cellContentRight: cellRect.right - parseFloat(cellStyle.paddingRight),
        cellRight: cellRect.right,
        headerContentLeft: headerRect.left + parseFloat(headerStyle.paddingLeft)
      };
    });

    expect(metrics.textAlign, `${path} (${viewport.name}) text-align`).toBe('left');
    expect(metrics.paddingLeft, `${path} (${viewport.name}) padding-left`).toBe('0px');
    expect(metrics.paddingRight, `${path} (${viewport.name}) padding-right`).toBe('0px');
    expect(metrics.overflowWrap, `${path} (${viewport.name}) overflow-wrap`).toBe('anywhere');
    expect(
      Math.abs(metrics.buttonLeft - metrics.headerContentLeft),
      `${path} (${viewport.name}) header alignment`
    ).toBeLessThanOrEqual(1);
    expect(
      Math.abs(metrics.buttonLeft - metrics.cellContentLeft),
      `${path} (${viewport.name}) cell alignment`
    ).toBeLessThanOrEqual(1);
    expect(metrics.buttonRight, `${path} (${viewport.name}) right edge within cell`).toBeLessThanOrEqual(
      metrics.cellRight + 1
    );
    expect(metrics.buttonScrollWidth, `${path} (${viewport.name}) no horizontal text overflow`).toBeLessThanOrEqual(
      metrics.buttonClientWidth + 1
    );

    if (viewport.expectMobileSticky) {
      expect(metrics.cellPosition, `${path} (${viewport.name}) sticky first column`).toBe('sticky');
      expect(metrics.buttonRight, `${path} (${viewport.name}) right edge within content box`).toBeLessThanOrEqual(
        metrics.cellContentRight + 1
      );
    }
  }
}

test('guardrails button table-links left-align with headers and wrap inside sticky mobile cells', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });

  await test.step('create a project for guardrails', async () => {
    await page.goto('/projects');
    await page.getByRole('button', { name: 'New project' }).first().click();
    const dialog = page.getByRole('dialog', { name: 'New project' });
    await expect(dialog).toBeVisible();
    await dialog.getByLabel('Name').fill(PROJECT_NAME);
    await dialog.getByRole('button', { name: 'Create project' }).click();
    await expect(page).toHaveURL(/\/projects\/[^/]+$/);
  });

  await test.step('create a guardrail check with a long unbroken name', async () => {
    await page.goto('/guardrails/checks');
    await page.locator('.toolbar .page-actions').getByRole('button', { name: 'New check' }).click();
    const dialog = page.getByRole('dialog', { name: 'New check' });
    await expect(dialog).toBeVisible();
    await dialog.getByLabel('Name').fill(LONG_CHECK_NAME);
    const projectSelect = dialog.getByLabel('Project');
    await expect(projectSelect.locator('option', { hasText: PROJECT_NAME })).toBeAttached();
    await projectSelect.selectOption({ label: PROJECT_NAME });
    await dialog.getByRole('button', { name: 'Save draft' }).click();
    const savedDialog = page.getByRole('dialog', { name: LONG_CHECK_NAME });
    await expect(savedDialog.getByRole('button', { name: /Activate revision/ })).toBeVisible();
    await savedDialog.getByRole('button', { name: 'Close' }).click();
    await expect(page.locator('tbody button.table-link', { hasText: LONG_CHECK_NAME })).toBeVisible();
  });

  await test.step('create a guardrail policy with a long unbroken name', async () => {
    await page.goto('/guardrails/policies');
    await page.locator('.toolbar .page-actions').getByRole('button', { name: 'New policy' }).click();
    const dialog = page.getByRole('dialog', { name: 'New policy' });
    await expect(dialog).toBeVisible();
    await dialog.getByLabel('Name').fill(LONG_POLICY_NAME);
    const projectSelect = dialog.getByLabel('Project');
    await expect(projectSelect.locator('option', { hasText: PROJECT_NAME })).toBeAttached();
    await projectSelect.selectOption({ label: PROJECT_NAME });
    await dialog.getByRole('button', { name: 'Save policy draft' }).click();
    const savedDialog = page.getByRole('dialog', { name: LONG_POLICY_NAME });
    await expect(savedDialog.getByRole('button', { name: 'Activate revision' })).toBeVisible();
    await savedDialog.getByRole('button', { name: 'Close' }).click();
    await expect(page.locator('tbody button.table-link', { hasText: LONG_POLICY_NAME })).toBeVisible();
  });

  await expectTableLinkAlignment(page, '/guardrails/checks', LONG_CHECK_NAME);
  await expectTableLinkAlignment(page, '/guardrails/policies', LONG_POLICY_NAME);
});
