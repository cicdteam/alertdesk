// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { APIRequestContext, Page } from '@playwright/test';

import { AM, API, expect, runAlert, runApps, runID, test } from './stack';

// rowOf is the row of the silences page with comment.
const rowOf = (page: Page, comment: string) => page.locator('main tbody tr').filter({ hasText: comment });

test('a silence is created from the card and removed on the silences page', async ({ page, request }) => {
  const crash = await runAlert(request, 'KubePodCrashLooping', `${runApps()[0]}-1`);
  const comment = `e2e ${runID()}`;

  await page.goto(`/a/${crash.id}`);
  await page.getByRole('button', { name: 'Silence', exact: true }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog.getByText('Matches 1 active alert', { exact: true })).toBeVisible();

  const create = dialog.getByRole('button', { name: 'Create silence' });
  await expect(create).toBeDisabled();
  await dialog.getByLabel('Comment').fill('   ');
  await expect(create).toBeDisabled();
  await dialog.getByLabel('Comment').fill(comment);
  await expect(create).toBeEnabled();

  await dialog.getByRole('radio', { name: 'this alert for the app' }).check();
  await expect(dialog.getByText('Matches 2 active alerts', { exact: true })).toBeVisible();
  await create.click();
  await expect(dialog).toHaveCount(0);
  // The server answers after its repoll: the card's reload already sees it.
  await expect(page.locator('main').getByText(/silenced by/)).toBeVisible();

  await page.goto('/silences');
  const row = rowOf(page, comment);
  await expect(row.getByRole('link', { name: '2 alerts muted', exact: true })).toBeVisible();
  await row.getByRole('button', { name: 'Remove' }).click();
  // In the middle of the window, as every dialog.
  const box = await page.getByRole('dialog').boundingBox();
  expect((box?.x ?? 0) + (box?.width ?? 0) / 2).toBeCloseTo((page.viewportSize()?.width ?? 0) / 2, 0);
  await page.getByRole('dialog').getByRole('button', { name: 'Cancel' }).click();
  await expect(page.getByRole('dialog')).toHaveCount(0);
  await expect(row.getByRole('button', { name: 'Remove' })).toBeFocused();
  await row.getByRole('button', { name: 'Remove' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Remove' }).click();
  await expect(row).toHaveCount(0);

  const silences = (await (await request.get(`${AM}/api/v2/silences`)).json()) as {
    comment: string;
    status: { state: string };
  }[];
  expect(silences.filter((s) => s.comment === comment && s.status.state === 'active')).toEqual([]);
});

// openSilence opens the silence dialog on the card of this run's
// KubePodCrashLooping of <a>-1, once its first preset is previewed.
async function openSilence(page: Page, request: APIRequestContext) {
  const crash = await runAlert(request, 'KubePodCrashLooping', `${runApps()[0]}-1`);
  await page.goto(`/a/${crash.id}`);
  await page.getByRole('button', { name: 'Silence', exact: true }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog.getByText('Matches 1 active alert', { exact: true })).toBeVisible();
  return dialog;
}

// On the dashboard a dialog that loads the alert comes first and gives way to
// the one of the silence.
test('the silence dialog has a name and gives the focus back to its button', async ({ page }) => {
  await page.goto('/');
  const bell = page.getByRole('button', { name: `Silence E2ESingle for shop/${runApps()[2]}`, exact: true });
  await bell.focus();
  await page.keyboard.press('Enter');
  const dialog = page.getByRole('dialog', { name: 'Silence the alert', exact: true });
  await expect(dialog.getByLabel('Comment')).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(dialog).toHaveCount(0);
  await expect(bell).toBeFocused();
});

test('adding an empty matcher sends nothing and says why', async ({ page, request }) => {
  const dialog = await openSilence(page, request);
  await dialog.getByText('Edit matchers').click();
  await dialog.getByRole('button', { name: 'Add matcher' }).click();
  await expect(dialog.getByText('Fix the matchers', { exact: true })).toBeVisible();
  // Past the 400 ms a preview waits for: the guard sees any request it sent.
  await page.waitForTimeout(1000);
});

test('an end past the longest silence is refused before sending', async ({ page, request }) => {
  const dialog = await openSilence(page, request);
  await dialog.getByLabel('Comment').fill(`e2e ${runID()}`);
  await dialog.getByLabel('Duration').selectOption('until');
  const later = new Date(Date.now() + 40 * 86_400_000);
  const p = (n: number) => String(n).padStart(2, '0');
  await dialog
    .getByLabel('Until', { exact: true })
    .fill(`${later.getFullYear()}-${p(later.getMonth() + 1)}-${p(later.getDate())}T12:00`);
  await expect(dialog.getByRole('button', { name: 'Create silence' })).toBeDisabled();
  await expect(dialog.getByText('At most 7d', { exact: true })).toBeVisible();
});

test('extend keeps the end, from the card and from the row', async ({ page, request }) => {
  const comment = `e2e extend ${runID()}`;
  const active = async () => {
    const all = (await (await request.get(`${AM}/api/v2/silences`)).json()) as {
      comment: string;
      endsAt: string;
      status: { state: string };
    }[];
    return all.filter((s) => s.comment === comment && s.status.state === 'active');
  };

  const dialog = await openSilence(page, request);
  await dialog.getByRole('radio', { name: 'only this alert' }).check();
  await dialog.getByLabel('Duration').selectOption('4h');
  await dialog.getByLabel('Comment').fill(comment);
  await dialog.getByRole('button', { name: 'Create silence' }).click();
  await expect(dialog).toHaveCount(0);
  const [created] = await active();
  if (!created) throw new Error('the silence was not created');

  // The card of a silenced alert extends and removes, it does not silence.
  await expect(page.getByRole('button', { name: 'Extend' })).toBeFocused();
  await expect(page.getByRole('button', { name: 'Silence', exact: true })).toHaveCount(0);
  await page.getByRole('button', { name: 'Extend' }).click();
  const ends = ((await dialog.getByText(/^ends /).textContent()) ?? '').replace('ends ', '');
  await dialog.getByRole('button', { name: 'Extend' }).click();
  await expect(dialog).toHaveCount(0);
  await expect(page.locator('main').getByText(new RegExp(`^silenced by .* until ${ends}$`))).toBeVisible();
  // Alertmanager replaces the silence: one active, an hour past the old end.
  const updated = await active();
  expect(updated).toHaveLength(1);
  expect(Date.parse(updated[0]?.endsAt ?? '') - Date.parse(created.endsAt)).toBe(3_600_000);

  await page.goto('/silences');
  const row = rowOf(page, comment);
  await row.getByRole('button', { name: 'Extend' }).click();
  const later = ((await dialog.getByText(/^ends /).textContent()) ?? '').replace('ends ', '');
  await dialog.getByRole('button', { name: 'Extend' }).click();
  await expect(dialog).toHaveCount(0);
  await expect(row.getByText(`until ${later}`, { exact: true })).toBeVisible();
  // The row is a new one, of the new id.
  await expect(row.getByRole('button', { name: 'Extend' })).toBeFocused();
  await row.getByRole('button', { name: 'Remove' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Remove' }).click();
  await expect(row).toHaveCount(0);
  expect(await active()).toEqual([]);
});

// The stack has no Kubernetes, so no preset offers a deployment here: its two
// silences are made through the API, as the dialog sends them.
test('one confirmation removes both silences of a deployment', async ({ page, request }) => {
  const comment = `e2e pair ${runID()}`;
  const name = `${runID()}-pair`;
  const pods = `${name}-[bcdf456789]{5,10}-[bcdfghjklmnpqrstvwxz2456789]{5}`; // internal/silence/rules.go podsOf
  const eq = (name: string, value: string) => ({ name, value, is_regex: false, is_equal: true });
  for (const m of [eq('deployment', name), { ...eq('pod', pods), is_regex: true }]) {
    const res = await request.post(`${API}/api/v1/silences`, {
      data: { source: 'e2e', matchers: [eq('namespace', 'shop'), m], duration: '1h', comment, confirmed: ['no_alertname'] },
    });
    expect(res.status()).toBe(201);
  }

  await page.goto('/silences');
  const row = rowOf(page, comment);
  await expect(row).toHaveCount(1);
  await expect(row.getByRole('rowheader')).toContainText(`Deployment shop/${name} and its pods`);
  await row.getByRole('button', { name: 'Remove' }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog.getByText(`Remove both silences of the deployment ${name}`)).toBeVisible();
  await expect(dialog.getByText(`namespace=shop, deployment=${name}`)).toBeVisible();
  await expect(dialog.getByText(`namespace=shop, pod=~${pods}`)).toBeVisible();
  await dialog.getByRole('button', { name: 'Remove' }).click();
  await expect(dialog).toHaveCount(0);
  await expect(row).toHaveCount(0);

  const silences = (await (await request.get(`${AM}/api/v2/silences`)).json()) as {
    comment: string;
    status: { state: string };
  }[];
  expect(silences.filter((s) => s.comment === comment).map((s) => s.status.state)).toEqual(['expired', 'expired']);
});
