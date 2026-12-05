import {type Page} from '@playwright/test';
import {expect, test} from './fixtures';
import {noBackupTarget} from './backupruns';

// openccu-lite task 531: the staged update is read in full before the system reboots into its
// recovery - the archive to its end, the checksums in it, the image's hardware. What the recovery
// would refuse is refused while the system still runs, and the Updates page says why; nothing
// reboots. The staged block says that the file was checked and what its image is.

const FILE = 'openccu-lite-aarch64-rpi3-2.1.0-rc.1.zip';
const STAGED = {file: FILE, size: 313_259_994, kind: 'zip', version: '2.1.0-rc.1', board: 'aarch64-rpi3', recovery_armed: false, checked: true, image: {version: '3.89.14', lite: '2.1.0-rc.1', product: 'rpi3', platform: 'rpi3'}};

/** GET /system-update with a staged file (or what `edit` makes of the answer). */
async function withUpdate(page: Page, edit: (j: Record<string, any>) => void) {
    // the install question's backup (task 225) is not what these specs are about
    await noBackupTarget(page);
    await page.route('**/api/system/v1/system-update', async (route) => {
        if (route.request().method() !== 'GET') return route.fallback();
        const response = await route.fetch();
        const j = await response.json();
        edit(j);
        await route.fulfill({response, json: j});
    });
}

for (const lang of [
    {code: 'en', install: 'Reboot and install', checked: 'Checked: the file is complete and matches its checksums. It contains openccu-lite 2.1.0-rc.1 (rpi3).', unchecked: 'Not checked yet: the file is read in full before the reboot.',
        platform: 'This update is for another hardware (rpi4); this system is rpi3. Nothing was changed.',
        checksum: 'The update file is damaged: openccu-lite-aarch64-rpi3-2.1.0-rc.1.img does not match its checksum; nothing was changed. Download or upload it again.'},
    {code: 'de', install: 'Neu starten und installieren', checked: 'Geprüft: Die Datei ist vollständig und passt zu ihren Prüfsummen. Sie enthält openccu-lite 2.1.0-rc.1 (rpi3).', unchecked: 'Noch nicht geprüft: Die Datei wird vor dem Neustart vollständig gelesen.',
        platform: 'Dieses Update ist für eine andere Hardware (rpi4); dieses System ist rpi3. Es wurde nichts geändert.',
        checksum: 'Die Update-Datei ist beschädigt: openccu-lite-aarch64-rpi3-2.1.0-rc.1.img passt nicht zu seiner Prüfsumme; es wurde nichts geändert. Laden Sie sie erneut herunter oder hoch.'},
]) {
    test(`the staged block says that the file was checked and what its image is (${lang.code})`, async ({page}) => {
        await page.addInitScript((code) => localStorage.setItem('ol.language', code), lang.code);
        let staged: Record<string, unknown> = STAGED;
        await withUpdate(page, (j) => { j.staged = staged; });
        await page.goto('/system/updates');
        const line = page.locator('[data-staged-checked]');
        await expect(line).toHaveAttribute('data-staged-checked', 'yes');
        await expect(line).toHaveText(lang.checked);
        const box = await page.locator('[data-update-install]').boundingBox();
        // a file occulited has not read since it started: the line says so, the buttons stay where they are
        staged = {...STAGED, checked: false, image: undefined};
        await page.reload();
        await expect(line).toHaveAttribute('data-staged-checked', 'no');
        await expect(line).toHaveText(lang.unchecked);
        expect(await page.locator('[data-update-install]').boundingBox()).toEqual(box);
    });

    test(`an install the check refuses reboots nothing and says why (${lang.code})`, async ({page}) => {
        await page.addInitScript((code) => localStorage.setItem('ol.language', code), lang.code);
        await withUpdate(page, (j) => { j.staged = STAGED; });
        let installs = 0;
        await page.route('**/api/system/v1/system-update/install', (route) => {
            installs++;
            return route.fulfill({status: 422, json: {error: 'update-platform', message: 'the update is for another hardware', detail: {image: 'rpi4', system: 'rpi3'}}});
        });
        await page.goto('/system/updates');
        await page.getByRole('button', {name: lang.install}).click();
        await page.getByRole('dialog').getByRole('button').last().click();
        await expect(page.getByText(lang.platform)).toBeVisible();
        expect(installs).toBe(1);
        // no reboot notice, no countdown, and the staged file is still offered
        await expect(page.locator('.ol-installnotice')).toHaveCount(0);
        await expect(page.locator('[data-recovery-bar]')).toHaveCount(0);
        await expect(page.getByRole('button', {name: lang.install})).toBeEnabled();
    });

    test(`a download whose image does not match its checksum is not staged (${lang.code})`, async ({page}) => {
        await page.addInitScript((code) => localStorage.setItem('ol.language', code), lang.code);
        await withUpdate(page, (j) => { j.feed.available = {version: '2.1.0-rc.1', name: FILE, size: 313_259_994, newer: true}; });
        await page.route('**/api/system/v1/system-update/download', (route) => route.fulfill({status: 422, json: {error: 'update-checksum', message: 'the update file is damaged', detail: {member: 'openccu-lite-aarch64-rpi3-2.1.0-rc.1.img'}}}));
        await page.goto('/system/updates');
        await page.locator('[data-update-download]').click();
        await expect(page.getByText(lang.checksum)).toBeVisible();
        await expect(page.locator('[data-staged]')).toHaveCount(0);
    });
}

test('the other refusals in words: damaged, incomplete, another boot partition, the file gone', async ({page}) => {
    await withUpdate(page, (j) => { j.staged = STAGED; });
    let answer: Record<string, unknown> = {};
    await page.route('**/api/system/v1/system-update/install', (route) => route.fulfill({status: 422, json: answer}));
    await page.goto('/system/updates');
    for (const [json, text] of [
        [{error: 'update-damaged', message: 'x', detail: {member: 'a.img'}}, 'The update file is damaged or incomplete; nothing was changed. Download or upload it again.'],
        [{error: 'update-checksum', message: 'x', detail: {member: 'extra.bin', missing: true}}, 'The update file is incomplete: extra.bin is missing in it; nothing was changed. Download or upload it again.'],
        [{error: 'update-boot-size', message: 'x', detail: {image: 128 << 20, system: 256 << 20}}, "This update does not fit this system: its boot partition has 128 MB, the system's has 256 MB. Nothing was changed."],
        [{error: 'update-missing', message: 'x', detail: {file: FILE}}, 'The staged update file is gone; nothing was changed. Download or upload it again.'],
    ] as const) {
        answer = json;
        await page.getByRole('button', {name: 'Reboot and install'}).click();
        await page.getByRole('dialog').getByRole('button').last().click();
        await expect(page.getByText(text)).toBeVisible();
    }
});

test('the check of a downloaded file shows how far it has read, on the download\'s own line', async ({page}) => {
    const download = {file: FILE, phase: 'downloading', received: 100 << 20, total: 300 << 20, checked: 0, check_total: 0, rate: 5 << 20, idle_s: 0, started: new Date().toISOString()};
    let d: Record<string, unknown> = download;
    await withUpdate(page, (j) => {
        j.feed.available = {version: '2.1.0-rc.1', name: FILE, size: 300 << 20, newer: true};
        j.feed.downloading = FILE;
        j.feed.download = d;
        j.busy = {phase: 'download', file: FILE};
    });
    await page.goto('/system/updates');
    const prog = page.locator('[data-download-progress]');
    await expect(prog).toHaveAttribute('data-download-progress', 'downloading');
    const box = await prog.boundingBox();
    d = {...download, phase: 'checking', received: 300 << 20, checked: 1_000_000_000, check_total: 2_400_000_000};
    await expect(prog).toHaveAttribute('data-download-progress', 'checking', {timeout: 8000});
    await expect(page.locator('[data-check-percent]')).toHaveText('41 %');
    await expect(prog.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '41');
    // the same box as while it downloaded
    expect(await prog.boundingBox()).toEqual(box);
    // a check that does not say how far it is: the words alone
    d = {...download, phase: 'checking', received: 300 << 20};
    await expect(page.locator('[data-check-percent]')).toHaveCount(0, {timeout: 8000});
    await expect(prog).toContainText('Checking the file…');
});

// occulited B-210: an upload cut short was refused as "zip: zip: not a valid zip file", in English
// only; every refusal of the upload has its words now
for (const lang of [
    {code: 'en', damaged: 'The update file is damaged or incomplete; nothing was changed. Download or upload it again.',
        texts: ['This archive is no firmware update: it has no license files (EULA). Nothing was changed.', 'This archive holds no system image (*.img). Nothing was changed.', 'This disk image is no system image: it has 2 partitions, three are expected (the third ext4). Nothing was changed.', 'This ext4 image is no system partition: its label is "data", "rootfs" is expected. Nothing was changed.', 'This file is no firmware update: a zip, a tgz, a disk image, a rootfs or a bootfs is expected. Nothing was changed.']},
    {code: 'de', damaged: 'Die Update-Datei ist beschädigt oder unvollständig; es wurde nichts geändert. Laden Sie sie erneut herunter oder hoch.',
        texts: ['Dieses Archiv ist kein Firmware-Update: Ihm fehlen die Lizenzdateien (EULA). Es wurde nichts geändert.', 'Dieses Archiv enthält kein System-Image (*.img). Es wurde nichts geändert.', 'Dieses Disk-Image ist kein System-Image: Es hat 2 Partitionen, erwartet werden drei (die dritte ext4). Es wurde nichts geändert.', 'Dieses ext4-Image ist keine System-Partition: Sein Label ist „data“, erwartet wird „rootfs“. Es wurde nichts geändert.', 'Diese Datei ist kein Firmware-Update: Erwartet wird ein zip, ein tgz, ein Disk-Image, ein rootfs oder ein bootfs. Es wurde nichts geändert.']},
]) {
    test(`an upload that is cut short or no firmware update is refused in words (${lang.code})`, async ({page}) => {
        await page.addInitScript((code) => localStorage.setItem('ol.language', code), lang.code);
        let answer: Record<string, unknown> = {};
        await page.route('**/api/system/v1/system-update/upload', (route) => route.fulfill({status: 422, json: answer}));
        await page.goto('/system/updates');
        const answers: [Record<string, unknown>, string][] = [
            [{error: 'update-damaged', message: 'the update file is damaged or incomplete: zip: not a valid zip file', detail: {member: 'the archive'}}, lang.damaged],
            [{error: 'update-rejected', message: 'x', detail: {reason: 'no-eula'}}, lang.texts[0]!],
            [{error: 'update-rejected', message: 'x', detail: {reason: 'no-image'}}, lang.texts[1]!],
            [{error: 'update-rejected', message: 'x', detail: {reason: 'disk-image', partitions: 2}}, lang.texts[2]!],
            [{error: 'update-rejected', message: 'x', detail: {reason: 'ext4-label', label: 'data'}}, lang.texts[3]!],
            [{error: 'update-rejected', message: 'x', detail: {reason: 'kind'}}, lang.texts[4]!],
        ];
        for (const [json, text] of answers) {
            answer = json;
            await page.locator('[data-update-file]').setInputFiles({name: 'openccu-lite-aarch64-rpi3-2.1.0-rc.1.zip', mimeType: 'application/zip', buffer: Buffer.from('PK')});
            await page.locator('[data-update-upload]').click();
            await expect(page.getByText(text)).toBeVisible();
        }
        await expect(page.getByText('zip: zip:')).toHaveCount(0);
    });
}
