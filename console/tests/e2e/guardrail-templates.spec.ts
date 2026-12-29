import { expect, test } from './journey';

test('policy templates provision checks only in the selected project and reuse them on the next draft', async ({
  page
}) => {
  const projectName = 'Policy template project';
  await page.goto('/projects');
  await page.getByRole('button', { name: 'New project' }).first().click();
  const project = page.getByRole('dialog', { name: 'New project' });
  await project.getByRole('textbox', { name: 'Name' }).fill(projectName);
  await project.getByRole('button', { name: 'Create project' }).click();
  await expect(page).toHaveURL(/\/projects\/[^/]+$/);
  const projectId = new URL(page.url()).pathname.split('/').at(-1);
  await page.goto('/guardrails/policies');
  const templates = page.getByRole('dialog', { name: 'Policy templates' });
  for (const name of ['Full data-loss prevention', 'Strict PII protection']) {
    await page.getByRole('button', { name: 'Use template', exact: true }).first().click({ timeout: 10000 });
    await templates.getByRole('combobox', { name: 'Project' }).selectOption({ label: projectName }, { timeout: 10000 });
    await templates.getByRole('button', { name: `Use template ${name}` }).click({ timeout: 10000 });
    const draft = page.getByRole('dialog', { name: 'New policy' });
    await expect(draft.getByRole('textbox', { name: 'Name' })).toHaveValue(name);
    const response = await page.request.get('/api/v1/guardrails');
    const inventory: { items: { project_id: string; name: string }[] } = await response.json();
    expect(
      inventory.items
        .filter((item) => item.project_id === projectId)
        .map((item) => item.name)
        .sort()
    ).toEqual(['Secret leak check', 'Strict PII check']);
    await draft.getByRole('button', { name: 'Save policy draft' }).click({ timeout: 10000 });
    await expect(page.getByRole('dialog', { name })).toBeVisible();
    await page
      .getByRole('dialog', { name })
      .getByRole('button', { name: 'Close', exact: true })
      .click({ timeout: 10000 });
    await expect(page.getByRole('dialog', { name })).toBeHidden();
  }
});
