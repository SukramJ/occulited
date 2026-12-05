import {type Page} from '@playwright/test';
import {expect, test} from './fixtures';
import {backupRuns} from './backupruns';

// occulited task 225: the Updates page backs up before it installs, as `occulited update install`
// does. Both install questions - Reboot and install, Download and install - carry "back up first",
// on while a backup target is enabled; the install starts when at least one target holds the new
// backup, and a backup that fails on every target installs nothing.

const FILE = 'openccu-lite-aarch64-rpi3-2.1.0-rc.1.zip';
const STAGED = {file: FILE, size: 313_259_994, kind: 'zip', version: '2.1.0-rc.1', board: 'aarch64-rpi3', recovery_armed: false, checked: true, image: {version: '3.89.14', lite: '2.1.0-rc.1', product: 'rpi3', platform: 'rpi3'}};

/** GET /system-update with a staged file; the install answers that it reboots. */
async function staged(page: Page) {
    await page.route('**/api/system/v1/system-update', async (route) => {
        if (route.request().method() !== 'GET') return route.fallback();
        const response = await route.fetch();
        const j = await response.json();
        j.staged = STAGED;
        await route.fulfill({response, json: j});
    });
    await page.route('**/api/system/v1/system-update/install', (route) => route.fulfill({status: 200, json: {armed: true, rebooting: true}}));
}

const dialog = (page: Page) => page.getByRole('dialog');

test('Reboot and install backs up first, to every enabled target, then installs', async ({page}) => {
    await staged(page);
    const order = await backupRuns(page);
    await page.goto('/system/updates');
    await page.locator('[data-update-install]').click();
    const check = dialog(page).locator('[data-dialog-check] input');
    await expect(check).toBeChecked();
    await expect(check).toBeEnabled();
    await expect(dialog(page).locator('[data-dialog-check]')).toHaveText('Back up first, to every enabled backup target');
    await expect(dialog(page).locator('[data-dialog-check-note]')).toHaveText('To USB, Build host, TrueNAS. The install starts when at least one of them holds the new backup.');
    await dialog(page).getByRole('button').last().click();
    await expect(page.getByText('Rebooting into the recovery system…')).toBeVisible({timeout: 15000});
    expect(order).toEqual(['backup', 'install']);
});

test('without the backup: installs at once', async ({page}) => {
    await staged(page);
    const order = await backupRuns(page);
    await page.goto('/system/updates');
    await page.locator('[data-update-install]').click();
    await dialog(page).locator('[data-dialog-check] input').uncheck();
    await dialog(page).getByRole('button').last().click();
    await expect(page.getByText('Rebooting into the recovery system…')).toBeVisible({timeout: 8000});
    expect(order).toEqual(['install']);
});

test('no enabled backup target: the choice is off and says why, the install goes on', async ({page}) => {
    await staged(page);
    const order = await backupRuns(page);
    await page.route('**/api/system/v1/backup/targets', async (route) => {
        const response = await route.fetch();
        const j = await response.json();
        for (const x of j.targets) x.enabled = false;
        await route.fulfill({response, json: j});
    });
    await page.goto('/system/updates');
    await page.locator('[data-update-install]').click();
    const check = dialog(page).locator('[data-dialog-check] input');
    await expect(check).not.toBeChecked();
    await expect(check).toBeDisabled();
    await expect(dialog(page).locator('[data-dialog-check-note]')).toHaveText('No backup target is enabled: set one up on the Backup page to back up here first.');
    await dialog(page).getByRole('button').last().click();
    await expect(page.getByText('Rebooting into the recovery system…')).toBeVisible({timeout: 8000});
    expect(order).toEqual(['install']);
});

test('a backup that fails on every target installs nothing', async ({page}) => {
    await staged(page);
    const order = await backupRuns(page, {fail: true});
    await page.goto('/system/updates');
    await page.locator('[data-update-install]').click();
    await dialog(page).getByRole('button').last().click();
    await expect(page.locator('.ol-notice').first()).toHaveText('The backup failed on every target: nothing was installed. The Backup page shows why.', {timeout: 15000});
    await expect(page.locator('[data-update-install]')).toBeEnabled();
    expect(order).toEqual(['backup']);
});

test('the question in German, its checkbox in the dialog without overflow', async ({page}) => {
    await page.addInitScript(() => localStorage.setItem('ol.language', 'de'));
    await staged(page);
    await backupRuns(page);
    await page.goto('/system/updates');
    await page.locator('[data-update-install]').click();
    await expect(dialog(page).locator('[data-dialog-check]')).toHaveText('Vorher sichern, auf jedes aktive Sicherungsziel');
    await expect(dialog(page).locator('[data-dialog-check-note]')).toHaveText('Auf USB, Build host, TrueNAS. Die Installation beginnt, sobald mindestens eines davon die neue Sicherung hat.');
    for (const sel of ['[data-dialog-check]', '[data-dialog-check-note]']) expect(await dialog(page).locator(sel).evaluate((e) => e.scrollWidth > e.clientWidth + 1)).toBe(false);
});
