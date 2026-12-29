import { expect, test } from './journey';

test('an uploaded OpenAPI operation can be certified and validated without dispatching a live request', async ({
  page,
  vendor
}) => {
  page.setDefaultTimeout(10000);
  const name = 'Browser REST catalog';
  const projectName = 'REST catalog project';
  await page.goto('/projects');
  await page.getByRole('button', { name: 'New project' }).first().click();
  const project = page.getByRole('dialog', { name: 'New project' });
  await project.getByRole('textbox', { name: 'Name' }).fill(projectName);
  await project.getByRole('button', { name: 'Create project' }).click();
  await expect(page).toHaveURL(/\/projects\/[^/]+$/);
  const spec = {
    openapi: '3.0.3',
    info: { title: 'Local inventory', version: '1' },
    servers: [{ url: vendor.endpoint }],
    paths: {
      '/records': { get: { operationId: 'listRecords', responses: { '200': { description: 'OK' } } } },
      '/updates': { post: { operationId: 'updateRecords', responses: { '200': { description: 'OK' } } } }
    }
  };
  await page.goto('/mcp-servers');
  await page.getByRole('button', { name: 'New server' }).first().click();
  const dialog = page.getByRole('dialog');
  await dialog.getByLabel('Name', { exact: true }).fill(name);
  await dialog.getByLabel('Project', { exact: true }).selectOption({ label: projectName });
  await dialog.getByLabel('Transport', { exact: true }).selectOption('openapi');
  await dialog.getByLabel('Upload file').check();
  await dialog
    .locator('input[type=file]')
    .setInputFiles({ name: 'inventory.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(spec)) });
  await expect(dialog.getByText('2 selected')).toBeVisible();
  await dialog.getByRole('checkbox', { name: /updateRecords/ }).uncheck();
  await expect(dialog.getByText('1 selected')).toBeVisible();
  await dialog.getByRole('button', { name: 'Save and certify' }).click();
  await expect(dialog).toBeHidden();
  await page.getByRole('link', { name: `Edit ${name}` }).click();
  await page.getByRole('link', { name: 'Certified tools' }).click();
  await expect(page.getByText('listRecords', { exact: true }).first()).toBeVisible();
  await expect(page.getByText('updateRecords', { exact: true })).toHaveCount(0);
  await page.getByRole('button', { name: 'Inspect listRecords' }).click();
  await page.getByRole('button', { name: 'Validate arguments' }).click();
  await expect(page.getByText('Arguments valid', { exact: true }).first()).toBeVisible();
});
