import {closeSync, mkdirSync, openSync, ftruncateSync} from 'node:fs';
import {dirname} from 'node:path';
import {type Page} from '@playwright/test';
import {expect, test} from './fixtures';

// occulited task 216 (the maintainer, 2026-12-03: "es gibt keine progress bar beim upload"): every
// upload shows its bytes going out - the bar, MB of MB with the percent, the rate - and then the
// server's check as a phase of its own. The stub reads the body slowly (the cookie
// stub-slow-upload=<KB/s>:<ms>: TCP holds the browser back, so its progress moves) and waits before
// it answers, which is the check. The bar takes a line that is there before and after: nothing moves.
//
// The files are sparse files on disk handed over by path: the browser reads them as it sends, and
// they take neither memory nor disk space. They must be large (12-24 MB): the loopback socket's
// buffers swallow several MB at once, and a smaller file reads as 90 % at the first look. The
// first version passed such files as buffers to setInputFiles, which Playwright carries as base64
// through the worker, the browser and the renderer - about 2.3 GB more at the peak with four
// workers, and CI's runner (6 GB) was OOM-killed there twice. The file's tests run one after
// another in one worker, so at most one upload per project is in flight.
test.describe.configure({mode: 'default'});

const MB = 1048576;
async function slow(page: Page, baseURL: string, kbps: number, checkMs: number) {
    await page.context().addCookies([{name: 'stub-slow-upload', value: `${kbps}:${checkMs}`, url: baseURL}]);
}
/** A sparse file of `size` bytes in the test's output directory: on disk, never in memory. */
function file(name: string, size: number): string {
    const path = test.info().outputPath(name);
    mkdirSync(dirname(path), {recursive: true});
    const fd = openSync(path, 'w');
    try {
        ftruncateSync(fd, size);
    } finally {
        closeSync(fd);
    }
    return path;
}
const percentOf = (text: string) => Number(/(\d+) %/.exec(text)?.[1] ?? NaN);

for (const lang of [
    {code: 'en', checking: 'Checking the file…', left: /left/},
    {code: 'de', checking: 'Die Datei wird geprüft…', left: /noch /},
]) {
    test(`system update: the bar moves with the bytes, then the check is a phase of its own (${lang.code})`, async ({page, baseURL}) => {
        await page.addInitScript((code) => localStorage.setItem('ol.language', code), lang.code);
        await slow(page, baseURL!, 4096, 2500);
        await page.goto('/system/updates');
        await page.locator('[data-update-file]').setInputFiles(file('openccu-lite-aarch64-rpi3-2.1.0-rc.1.zip', 24 * MB));
        await page.locator('[data-update-upload]').click();
        const bar = page.locator('[data-upload-slot="system-update"] [data-upload-progress]');
        const figures = bar.locator('[data-upload-figures]');
        // the bytes: the percent below 100 and growing, MB of MB, the rate and the time left
        await expect(bar).toHaveAttribute('data-upload-progress', 'sending');
        await expect(figures).toHaveText(/\/ 24\.0 MB · \d+ %/);
        await expect.poll(async () => percentOf((await figures.textContent()) ?? ''), {timeout: 10_000}).toBeGreaterThan(0);
        const first = percentOf((await figures.textContent()) ?? '');
        expect(first).toBeLessThan(100);
        await expect.poll(async () => percentOf((await figures.textContent()) ?? ''), {timeout: 10_000}).toBeGreaterThan(first);
        await expect(figures).toHaveText(/(KB|MB)\/s/);
        await expect(figures).toHaveText(lang.left);
        await expect(bar.getByRole('progressbar')).toHaveAttribute('aria-valuenow', /\d+/);
        // every byte out: the check, the bar full and dimmed
        await expect(bar).toHaveAttribute('data-upload-progress', 'checking', {timeout: 15_000});
        await expect(figures).toHaveText(lang.checking);
        await expect(bar.locator('.checking')).toHaveCount(1);
        // the answer: the bar is gone with the busy state
        await expect(page.locator('[data-upload-slot="system-update"]')).toHaveCount(0, {timeout: 10_000});
    });
}

test('radio firmware: the bar takes the hint\'s line, and the panel keeps its height', async ({page, baseURL}) => {
    await slow(page, baseURL!, 4096, 1500);
    await page.goto('/system/updates');
    const card = page.locator('.fw-module').first();
    const hint = card.locator('[data-upload-hint]');
    await expect(hint).toBeVisible();
    const before = await card.boundingBox();
    await card.locator('input[type="file"]').setInputFiles(file('dualcopro_update_blhmip-4.4.23.eq3', 16 * MB));
    await card.locator('.fw-upload').getByRole('button', {name: 'Upload', exact: true}).click();
    const bar = card.locator('[data-upload-slot="radio-firmware"] [data-upload-progress]');
    await expect(bar).toBeVisible();
    await expect(hint).toHaveCount(0);
    expect((await card.boundingBox())?.height).toBe(before?.height);
    await expect(bar).toHaveAttribute('data-upload-progress', 'checking', {timeout: 15_000});
    expect((await card.boundingBox())?.height).toBe(before?.height);
    await expect(hint).toBeVisible({timeout: 10_000});
    await expect(page.locator('.ol-notice', {hasText: 'Uploaded: dualcopro_update_blhmip-4.4.23.eq3'})).toBeVisible();
});

test('restore, addon archive, device firmware: the bar in a line that is always there', async ({page, baseURL}) => {
    await slow(page, baseURL!, 4096, 1500);
    // the restore's check: the line under the file field, before and during the upload
    await page.route('**/api/system/v1/restore/space', (route) => route.fulfill({json: {max_bytes: 4096 * MB, reserve_bytes: 0, free_bytes: 8192 * MB}}));
    await page.goto('/system/backup');
    const restore = page.locator('[data-upload-slot="restore"]');
    const panel = page.locator('[data-section="restore"]');
    const height = async () => [(await restore.boundingBox())?.height, (await panel.boundingBox())?.height];
    const slot = await height();
    expect(slot[0]).toBeGreaterThan(10);
    await page.locator('input[type="file"][accept=".sbk,.age"]').setInputFiles(file('x.sbk', 12 * MB));
    await page.locator('[data-section="restore"]').getByRole('button', {name: 'Check', exact: true}).click();
    await expect(restore.locator('[data-upload-progress]')).toBeVisible();
    expect(await height()).toEqual(slot);
    await expect(restore.locator('[data-upload-progress="checking"] [data-upload-figures]')).toHaveText('Checking the backup…', {timeout: 15_000});
    await expect(restore.locator('[data-upload-progress]')).toHaveCount(0, {timeout: 10_000});
    await expect(page.getByText('not a backup of this kind')).toBeVisible();
    expect((await restore.boundingBox())?.height).toEqual(slot[0]);

    // the addon archive: the bar under the form while the bytes go, the install status after
    await page.goto('/addons');
    const addon = page.locator('[data-upload-slot="addon-install"]');
    const aslot = (await addon.boundingBox())?.height;
    await page.locator('[data-install-file]').setInputFiles(file('x.tar.gz', 12 * MB));
    await page.locator('[data-install-file-submit]').click();
    await expect(addon.locator('[data-upload-progress]')).toBeVisible();
    expect((await addon.boundingBox())?.height).toEqual(aslot);
    await expect(addon.locator('[data-upload-progress]')).toHaveCount(0, {timeout: 20_000});
    await expect(page.getByText('no update_script in the archive')).toBeVisible();

    // a device firmware bundle in its dialog
    await page.goto('/system/updates');
    await page.locator('[data-upload-open]').click();
    const dialog = page.getByRole('dialog');
    await dialog.locator('input[type="file"]').setInputFiles(file('HmIP-STHD-1.4.8.tgz', 12 * MB));
    await dialog.getByRole('button', {name: 'Deploy'}).click();
    await expect(dialog.locator('[data-upload-slot="firmware"] [data-upload-progress]')).toBeVisible();
    await expect(page.getByText('Deployed: HmIP-STHD 1.4.8')).toBeVisible({timeout: 20_000});
});
