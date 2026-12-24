import { askPlayground, expect, owner, route, session, test } from './journey';

test('an operator sets up the installation and brings a route online', async ({ page, vendor }) => {
  const provider = 'browser-vendor';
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
    await page.getByRole('textbox', { name: 'Provider name' }).fill(provider);
    await page.getByRole('textbox', { name: 'Endpoint' }).fill(vendor.endpoint);
    await page.getByRole('textbox', { name: 'API key' }).fill(vendor.secret);
    await page.getByRole('button', { name: 'Connect & discover models' }).click();
    await page.getByRole('checkbox', { name: vendor.model }).check();
    await page.getByRole('textbox', { name: 'Model slug' }).fill(route);
    await page.getByRole('button', { name: 'Activate & publish' }).click();
    await expect(page.getByRole('heading', { name: 'Provider activated' })).toBeVisible();
    await page.getByRole('link', { name: 'View routes', exact: true }).click();
    await expect(page).toHaveURL(/\/routes$/);
    await expect(page.getByRole('cell').filter({ has: page.getByText(route, { exact: true }) })).toBeVisible();
  });

  await test.step('review and save the model capabilities', async () => {
    await page.goto('/models');
    const editor = page.getByRole('dialog', { name: 'Edit capabilities' });
    for (const enable of [false, true]) {
      await page.getByRole('button', { name: 'Edit capabilities' }).click();
      await expect(editor.getByRole('checkbox', { checked: true })).toHaveCount(enable ? 1 : 2);
      await editor.getByRole('checkbox', { name: /generation.*openai.*streaming/i }).setChecked(enable);
      await editor.getByRole('button', { name: 'Save capabilities' }).click();
      await expect(editor).toBeHidden();
    }
  });

  await test.step('publish a second route with the editor defaults', async () => {
    await page.goto('/routes/new');
    await page.getByRole('textbox', { name: 'Model slug' }).fill('second-route');
    await page
      .getByRole('combobox', { name: 'Provider model' })
      .selectOption({ label: `${provider} · ${vendor.model}` });
    await page.getByText('Protocol, fidelity & tool execution', { exact: true }).click();
    await expect(page.getByRole('combobox', { name: 'Fidelity mode' })).toHaveValue('transformed');
    await page.getByRole('button', { name: 'Save & publish' }).click();
    await expect(page).toHaveURL(/\/routes$/);
    await expect(page.getByRole('cell').filter({ has: page.getByText('second-route', { exact: true }) })).toBeVisible();
  });

  await test.step('wait until the gateway serves it', async () => {
    await expect(async () => {
      await expect(await askPlayground(page, false)).toContainText(vendor.answer, { timeout: 1000 });
    }).toPass();
  });

  await page.context().storageState({ path: session });
});
