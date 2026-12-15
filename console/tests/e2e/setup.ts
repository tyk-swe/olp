import { askPlayground, expect, owner, route, session, test } from './journey';

test('an operator sets up the installation and brings a route online', async ({ page, vendor }) => {
  await test.step('create the owner account', async () => {
    await page.goto('/');
    await expect(page).toHaveURL(/\/setup$/);
    await page.getByLabel('Display name').fill(owner.name);
    await page.getByLabel('Work email').fill(owner.email);
    await page.getByLabel('Password', { exact: true }).fill(owner.password);
    await page.getByLabel('Confirm password').fill(owner.password);
    await page.getByLabel('Setup token').fill(process.env.OLP_E2E_SETUP_TOKEN ?? '');
    await page.getByRole('button', { name: 'Create owner account' }).click();
    await expect(page.getByRole('heading', { name: 'Set up your gateway' })).toBeVisible();
  });

  await test.step('connect and activate a provider', async () => {
    await page.getByRole('link', { name: 'Connect a provider' }).click();
    await page.getByRole('combobox', { name: 'Provider' }).selectOption({ label: 'OpenAI-compatible' });
    await page.getByRole('textbox', { name: 'Provider name' }).fill('browser-vendor');
    await page.getByRole('textbox', { name: 'Endpoint' }).fill(vendor.endpoint);
    await page.getByRole('textbox', { name: 'API key' }).fill(vendor.secret);
    await page.getByRole('button', { name: 'Connect & discover models' }).click();
    await page.getByRole('checkbox', { name: vendor.model }).check();
    await page.getByRole('button', { name: 'Activate provider' }).click();
    await expect(page.getByRole('heading', { name: 'Provider activated' })).toBeVisible();
  });

  await test.step('publish a route to it', async () => {
    await page.getByRole('link', { name: 'Create a route' }).click();
    await page.getByRole('textbox', { name: 'Model slug' }).fill(route);
    const targetModel = page.getByRole('combobox', { name: 'Provider model' });
    await expect(targetModel).toContainText(vendor.model);
    await targetModel.selectOption({ index: 1 });
    await page.getByText('Protocol, fidelity & tool execution', { exact: true }).click();
    await page
      .getByRole('combobox', { name: 'Fidelity mode' })
      .selectOption({ label: 'Transformed · translate or redact deliberately' });
    await page.getByRole('button', { name: 'Save & publish' }).click();
    await expect(page).toHaveURL(/\/routes$/);
    await expect(page.getByRole('cell', { name: route })).toBeVisible();
  });

  await test.step('wait until the gateway serves it', async () => {
    await expect(async () => {
      await expect(await askPlayground(page, false)).toContainText(vendor.answer, { timeout: 1000 });
    }).toPass();
  });

  await page.context().storageState({ path: session });
});
