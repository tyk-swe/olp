import { expect, route, test } from './journey';

test('an end user can move between a lifetime budget and a recurring budget with throttle and rollover', async ({
  page
}) => {
  page.setDefaultTimeout(10000);
  const projectName = 'Budget behavior project';
  await page.goto('/projects');
  await page.getByRole('button', { name: 'New project' }).first().click();
  const project = page.getByRole('dialog', { name: 'New project' });
  await project.getByRole('textbox', { name: 'Name' }).fill(projectName);
  await project.getByRole('button', { name: 'Create project' }).click();
  await expect(page).toHaveURL(/\/projects\/[^/]+$/);
  await page.getByRole('link', { name: 'End users', exact: true }).click({ timeout: 10000 });
  await page.getByRole('button', { name: 'Add end user' }).click({ timeout: 10000 });
  const form = page.getByRole('dialog');
  await form.getByLabel('End-user ID or SHA-256 hash').fill('tier-customer');
  await form.getByText('Custom limit overrides', { exact: true }).first().click({ timeout: 10000 });
  await form.getByLabel('Total / lifetime budget').fill('55');
  await form.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(form).toBeHidden();
  const table = page.getByRole('region', { name: 'Project end users' });
  await expect(table).toContainText('/lifetime');
  await table.getByRole('button', { name: /Edit/ }).first().click();
  await form.locator('summary').filter({ hasText: 'Custom limit overrides' }).click();
  await form.getByLabel('Budget duration').fill('10d');
  await form.getByLabel('Enforcement mode').selectOption('throttle');
  await form.getByLabel('Rate after exhaustion').fill('25');
  await form.getByLabel('Fallback requests per minute').fill('15');
  await form.getByText('Budget rollover', { exact: true }).click();
  await form.getByLabel('Carry overspend into the next period').check();
  await form.getByLabel('Unused balance carryover cap').fill('7.5');
  await form.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(form).toBeHidden();
  await expect(table).toContainText('/10d');
  await expect(table).toContainText('Throttle');
  await expect(table).toContainText('Rollover');
  await page.reload();
  await table.getByRole('button', { name: /Edit/ }).first().click();
  await form.locator('summary').filter({ hasText: 'Custom limit overrides' }).click();
  await expect(form.getByLabel('Rate after exhaustion')).toHaveValue('25');
  await expect(form.getByLabel('Unused balance carryover cap')).toHaveValue(/^7\.50*$/);
  await expect(form.getByLabel('Carry overspend into the next period')).toBeChecked();
});

test('a group can throttle and roll over a recurring budget, then clear both settings', async ({ page }) => {
  page.setDefaultTimeout(10000);
  const name = 'Browser shared cap';
  await page.goto('/budgets/groups');
  await page.getByRole('button', { name: 'New group' }).first().click();
  const dialog = page.getByRole('dialog');
  await dialog.getByLabel('Group name').fill(name);
  await dialog.getByLabel('Daily cost limit').fill('20');
  await dialog.getByLabel('Requests per minute', { exact: true }).fill('100');
  await dialog.getByLabel('Enforcement mode').selectOption('throttle');
  await dialog.getByLabel('Rate after exhaustion').fill('25');
  await dialog.getByText('Budget rollover', { exact: true }).click();
  await dialog.getByLabel('Carry overspend into the next period').check();
  await dialog.getByLabel('Unused balance carryover cap').fill('5');
  await dialog.getByRole('button', { name: 'Create group' }).click();
  await expect(dialog).toBeHidden();
  const row = page.getByRole('row').filter({ hasText: name });
  await expect(row).toContainText('Throttle');
  await expect(row).toContainText('Rollover enabled');
  await row.getByRole('button', { name: /Edit/ }).click();
  await expect(dialog.getByLabel('Rate after exhaustion')).toHaveValue('25');
  await dialog.getByLabel('Enforcement mode').selectOption('hard');
  await dialog.getByLabel('Unused balance carryover cap').clear();
  await dialog.getByLabel('Carry overspend into the next period').uncheck();
  await dialog.getByRole('button', { name: 'Save changes' }).click();
  await expect(dialog).toBeHidden();
  await page.reload();
  await expect(row).toContainText('Hard cap');
  await expect(row).not.toContainText('Rollover enabled');
});

test('key creation persists the selected throttle percentage and rollover ceiling', async ({ page }) => {
  page.setDefaultTimeout(10000);
  await page.goto('/keys/new');
  await page.getByRole('textbox', { name: 'Key name' }).fill('Browser throttle key');
  await page.getByRole('combobox', { name: 'Routes', exact: true }).fill(route);
  await page.getByRole('option', { name: new RegExp(`^${route}`) }).click();
  await page.getByLabel('Monthly cost budget', { exact: true }).fill('20');
  await page.getByLabel('Enforcement mode', { exact: true }).first().selectOption('throttle');
  await page.getByLabel('Rate after exhaustion').fill('30');
  await page.getByLabel('Fallback requests per minute').fill('10');
  await page.getByText('Budget rollover', { exact: true }).first().click();
  await page.getByLabel('Unused balance carryover cap').fill('3.25');
  const created = page.waitForResponse(
    (response) => response.request().method() === 'POST' && new URL(response.url()).pathname === '/api/v1/api-keys'
  );
  await page.getByRole('button', { name: 'Create and show key' }).click();
  const response = await created;
  expect(response.ok()).toBe(true);
  const { id } = await response.json();
  await page.getByRole('button', { name: 'I have saved the key' }).click();
  const detail = await page.request.get(`/api/v1/api-keys/${id}`);
  expect(await detail.json()).toMatchObject({
    enforcement_mode: 'throttle',
    throttle_percent: 30,
    throttle_requests_per_minute: 10,
    rollover_unused_cap: '3.25'
  });
});
