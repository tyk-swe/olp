import { expect, test } from './journey';

test('provider request drawers share a credential and preserve unsaved native parameters', async ({ page }) => {
  page.setDefaultTimeout(10000);
  await page.route('**/api/v1/provider-resource-contracts', (route) =>
    route.fulfill({
      json: {
        endpoints: ['create', 'list'].map((action) => ({
          operation: 'fine_tuning',
          surface: 'openai',
          kind: 'fine_tuning_job',
          action,
          method: action === 'create' ? 'POST' : 'GET',
          pattern: '/v1/fine_tuning/jobs',
          ancestors: [],
          metered: false
        }))
      }
    })
  );
  await page.route('**/gemini/v1beta/agents', (route) =>
    route.fulfill({ json: { agents: [], next_page_token: 'page-two' } })
  );
  await page.goto('/provider-resources');
  const menu = page.getByRole('button', { name: 'More provider resource actions' });
  await menu.click();
  await page.getByRole('button', { name: 'List and manage agents' }).click();
  const dialog = page.getByRole('dialog', { name: 'Provider API requests' });
  await dialog.getByLabel('Inference API key').fill('olp_listing');
  await dialog.getByRole('button', { name: 'List my agents' }).click();
  await expect(dialog.getByRole('button', { name: 'Next page' })).toBeVisible();
  await dialog.getByRole('button', { name: 'Close', exact: true }).click();
  await menu.click();
  await page.getByRole('button', { name: 'List and manage native resources' }).click();
  await expect(dialog.getByLabel('Inference API key')).toHaveValue('olp_listing');
  await dialog.getByRole('button', { name: 'Add field' }).first().click();
  await dialog.getByLabel('Field 1 key').fill('limit');
  await dialog.getByLabel('Field 1 value').fill('10');
  const action = dialog.getByRole('combobox', { name: 'Action', exact: true });
  await action.selectOption('POST /v1/fine_tuning/jobs');
  const confirmation = page.getByRole('dialog', { name: 'Discard unsaved changes?' });
  await expect(confirmation).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(action).toHaveValue('GET /v1/fine_tuning/jobs');
  await expect(dialog.getByLabel('Field 1 value')).toHaveValue('10');
  await action.selectOption('POST /v1/fine_tuning/jobs');
  await confirmation.getByRole('button', { name: 'Discard changes' }).click();
  await expect(action).toHaveValue('POST /v1/fine_tuning/jobs');
  await expect(dialog.getByRole('button', { name: 'Create resource' })).toBeVisible();
});
