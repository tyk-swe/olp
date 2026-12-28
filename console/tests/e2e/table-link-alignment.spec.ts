import type { Page } from '@playwright/test';
import { expect, test } from './journey';

async function selectProject(dialog: ReturnType<Page['getByRole']>, projectName: string) {
  const project = dialog.getByRole('combobox', { name: 'Project' });
  await expect(project.locator('option', { hasText: projectName })).toHaveCount(1);
  await project.selectOption({ label: projectName });
}

async function expectTableLinkAlignment(page: Page, name: string, { mobile }: { mobile: boolean }) {
  const button = page.getByRole('button', { name, exact: true });
  await expect(button).toBeVisible();

  const metrics = await button.evaluate((el) => {
    const style = getComputedStyle(el);
    const cell = el.closest('td');
    const table = el.closest('table');
    const header = table?.querySelector<HTMLElement>('thead th:first-child');
    if (!cell || !header) {
      throw new Error('Expected button.table-link inside a data table with a header');
    }

    const headerStyle = getComputedStyle(header);
    const cellStyle = getComputedStyle(cell);
    const headerRect = header.getBoundingClientRect();
    const buttonRect = el.getBoundingClientRect();
    const cellRect = cell.getBoundingClientRect();

    const headerContentLeft = headerRect.left + parseFloat(headerStyle.paddingLeft);
    const cellContentRight = cellRect.right - parseFloat(cellStyle.paddingRight);

    return {
      textAlign: style.textAlign,
      paddingLeft: style.paddingLeft,
      paddingRight: style.paddingRight,
      leftDelta: Math.abs(buttonRect.left - headerContentLeft),
      overflowsCell: buttonRect.right > cellRect.right + 1,
      overflowsContentBox: buttonRect.right > cellContentRight + 1,
      cellScrollOverflow: cell.scrollWidth > cell.clientWidth + 1,
      cellPosition: cellStyle.position
    };
  });

  expect(metrics.textAlign).toBe('left');
  expect(metrics.paddingLeft).toBe('0px');
  expect(metrics.paddingRight).toBe('0px');
  expect(metrics.leftDelta).toBeLessThanOrEqual(1);
  expect(metrics.overflowsCell).toBe(false);
  expect(metrics.overflowsContentBox).toBe(false);
  expect(metrics.cellScrollOverflow).toBe(false);
  if (mobile) {
    expect(metrics.cellPosition).toBe('sticky');
  }
}

test('guardrail table-link buttons align with headers and wrap within mobile sticky cells', async ({ page }) => {
  const projectName = 'Guardrails alignment project';
  const checkName = 'Guardrail check LongUnbrokenGuardrailCheckIdentifierForStickyCellWrapping';
  const policyName = 'Guardrail policy LongUnbrokenGuardrailPolicyIdentifierForStickyCellWrapping';

  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto('/projects');
  await page.getByRole('button', { name: 'New project' }).first().click();
  const projectDialog = page.getByRole('dialog', { name: 'New project' });
  await expect(projectDialog).toBeVisible();
  await projectDialog.getByRole('textbox', { name: 'Name' }).fill(projectName);
  await projectDialog.getByRole('button', { name: 'Create project' }).click();
  await expect(page).toHaveURL(/\/projects\/[^/]+$/);

  await page.goto('/guardrails/checks');
  await page.locator('.toolbar .page-actions').getByRole('button', { name: 'New check' }).click();

  const checkDialog = page.getByRole('dialog', { name: 'New check' });
  await expect(checkDialog).toBeVisible();
  await checkDialog.getByRole('textbox', { name: 'Name' }).fill(checkName);
  await selectProject(checkDialog, projectName);
  const checkSaved = page.waitForResponse(
    (response) => response.url().includes('/api/v1/guardrails') && response.request().method() === 'POST'
  );
  await checkDialog.getByRole('button', { name: 'Save draft' }).click();
  expect((await checkSaved).status()).toBeLessThan(300);
  const savedCheckDialog = page.getByRole('dialog', { name: checkName });
  await expect(savedCheckDialog).toBeVisible();
  await savedCheckDialog.getByRole('button', { name: 'Close' }).click();
  await expect(savedCheckDialog).toBeHidden();

  await expectTableLinkAlignment(page, checkName, { mobile: false });
  await page.setViewportSize({ width: 375, height: 800 });
  await expectTableLinkAlignment(page, checkName, { mobile: true });

  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto('/guardrails/policies');
  await page.locator('.toolbar .page-actions').getByRole('button', { name: 'New policy' }).click();

  const policyDialog = page.getByRole('dialog', { name: 'New policy' });
  await expect(policyDialog).toBeVisible();
  await policyDialog.getByRole('textbox', { name: 'Name' }).fill(policyName);
  await selectProject(policyDialog, projectName);
  const policySaved = page.waitForResponse(
    (response) => response.url().includes('/api/v1/guardrail-policies') && response.request().method() === 'POST'
  );
  await policyDialog.getByRole('button', { name: 'Save policy draft' }).click();
  expect((await policySaved).status()).toBeLessThan(300);
  const savedPolicyDialog = page.getByRole('dialog', { name: policyName });
  await expect(savedPolicyDialog).toBeVisible();
  await savedPolicyDialog.getByRole('button', { name: 'Close' }).click();
  await expect(savedPolicyDialog).toBeHidden();

  await expectTableLinkAlignment(page, policyName, { mobile: false });
  await page.setViewportSize({ width: 375, height: 800 });
  await expectTableLinkAlignment(page, policyName, { mobile: true });
});
