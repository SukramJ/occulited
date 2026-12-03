import {type Page, type Route} from '@playwright/test';
import {expect, test} from './fixtures';
import {fitsWindow} from './scroll';

// task 214: where the radio interfaces' history and the device values are kept - occulited's
// database file. occulited task 161 moved it from the Log settings' third tab to System → Storage
// and made its setting one choice: immediately, 5 min to 24 h, only at shutdown. The stub is the
// VM: persistent by default (immediately), the file open.

const STORE = '**/api/system/v1/datastore';

async function openHistory(page: Page, url = '/system/storage') {
    page.on('dialog', (dlg) => {
        throw new Error(`native dialog: ${dlg.message()}`);
    });
    await page.goto(url);
    await expect(page.locator('[data-setting="datastore-write"]')).toBeVisible();
    return page.locator('[data-datastore]');
}

async function answer(page: Page, patch: Record<string, unknown>) {
    await page.route(STORE, async (route: Route) => {
        if (route.request().method() !== 'GET') return route.fallback();
        const response = await route.fetch();
        await route.fulfill({response, json: {...(await response.json()), ...patch}});
    });
}

const choice = (page: Page, c: string) => page.locator(`[data-setting="datastore-write"] [data-choice="${c}"]`);

test('the choices, the figures and a save that applies at once', async ({page}) => {
    const panel = await openHistory(page);
    await expect(page.getByRole('heading', {level: 2, name: 'History and device values'})).toBeVisible();
    const buttons = page.locator('[data-setting="datastore-write"] [data-choice]');
    await expect(buttons).toHaveText(['Immediately', '5 min', '15 min', '1 h', '6 h', '24 h', 'Only at shutdown']);
    await expect(choice(page, 'immediately')).toHaveAttribute('aria-pressed', 'true');
    const risk = panel.locator('[data-ds-risk]');
    await expect(risk).toHaveAttribute('data-ds-risk', 'immediately');
    await expect(risk).toContainText('The times of values reported again unchanged and the last use of the API tokens are written every 1 h.');
    await expect(risk).toContainText('Never settings or names: those are always written at once.');
    await expect(risk).toContainText('Default of this system: Immediately.');
    await expect(panel.locator('[data-figure="rows"]')).toHaveText('500 samples');
    await expect(panel.locator('[data-figure="size"]')).toHaveText('65.5 kB');
    // task 228's shape: a location id and a folder, the default on the userfs
    await expect(panel.locator('[data-figure="location"]')).toHaveText('userfs · etc/occulite/data');
    // task 194: the state store's datapoints; persistent writes the unchanged reports' times at the
    // interval, so it has a next write
    await expect(panel.locator('[data-figure="state"]')).toHaveText('34 datapoints');
    await expect(panel.locator('[data-figure="next-sync"]')).toBeVisible();
    // occulited task 209: persistent appends to the delta like the other steps
    await expect(panel.locator('[data-figure="delta"]')).toHaveText('4.1 kB');
    await expect(panel.locator('[data-figure="last-full"]')).toBeVisible();
    // nothing changed: nothing to save
    const save = panel.getByRole('button', {name: 'Save'}).first();
    await expect(save).toBeDisabled();
    await page.locator('[data-setting="datastore-write"]').getByRole('button', {name: 'Help'}).click();
    await expect(page.getByText(/Settings, names and everything else you configure are not affected/)).toBeVisible();
    await page.keyboard.press('Escape');
    // the buttons keep their size when the choice moves
    const box = (await choice(page, '6h').boundingBox())!;
    await choice(page, '6h').click();
    await expect(choice(page, '6h')).toHaveAttribute('aria-pressed', 'true');
    await expect(choice(page, 'immediately')).toHaveAttribute('aria-pressed', 'false');
    const after = (await choice(page, '6h').boundingBox())!;
    expect([after.width, after.height]).toEqual([box.width, box.height]);
    await expect(risk).toHaveAttribute('data-ds-risk', 'interval');
    await expect(risk).toContainText('What is new is appended every 6 h and when the system service stops');
    await expect(risk).toContainText('A power cut loses up to 6 h of history, device values and the last use of the API tokens.');
    let body: unknown;
    await page.route(STORE, async (route) => {
        if (route.request().method() === 'PUT') body = route.request().postDataJSON();
        await route.fallback();
    });
    await save.click();
    await expect(panel.getByText('Saved and applied.')).toBeVisible();
    expect(body).toEqual({mode: 'ram-sync', sync_interval: '6h', location: '', radio_history: true, system_history: true});
    // occulited task 196: the delta appends what is new and the file is written whole once a week
    await expect(panel.locator('[data-figure="delta"]')).toHaveText('12.3 kB');
    await expect(panel.locator('[data-figure="last-full"]')).toBeVisible();
    await expect(save).toBeDisabled();
    // only at shutdown: the file stays, the next write is the stop
    await choice(page, 'shutdown').click();
    await expect(risk).toHaveAttribute('data-ds-risk', 'shutdown');
    await expect(risk).toContainText('A power cut loses everything recorded since the system started.');
    await save.click();
    await expect.poll(() => body).toEqual({mode: 'ram', sync_interval: '', location: '', radio_history: true, system_history: true});
    await expect(panel.locator('[data-figure="next-sync"]')).toHaveText('at shutdown');
    await expect(panel.locator('[data-figure="size"]')).toHaveText('65.5 kB');
    await expect(choice(page, 'shutdown')).toHaveAttribute('aria-pressed', 'true');
    // back to the product's default: the empty setting
    await choice(page, 'immediately').click();
    await save.click();
    await expect.poll(() => body).toEqual({mode: '', sync_interval: '', location: '', radio_history: true, system_history: true});
});

// task 213: the hint under the choice keeps its box whichever step is chosen - the three share one
// cell, the inactive ones hidden - and says what "Immediately" writes since task 209
test('the hint keeps its size across the steps', async ({page}) => {
    const panel = await openHistory(page);
    const risk = panel.locator('[data-ds-risk]');
    const visible = risk.locator('[data-risk-text]:not([aria-hidden="true"])');
    await expect(visible).toHaveCount(1);
    await expect(visible).toHaveAttribute('data-risk-text', 'immediately');
    await expect(visible).toContainText('is appended at once, a few hundred bytes each time - the most frequent writes; the whole file is written once a week.');
    await expect(risk.locator('[data-risk-text="interval"]')).toBeHidden();
    const box = (await risk.boundingBox())!;
    for (const [c, r] of [['15min', 'interval'], ['24h', 'interval'], ['shutdown', 'shutdown'], ['immediately', 'immediately']]) {
        await choice(page, c).click();
        await expect(risk).toHaveAttribute('data-ds-risk', r);
        await expect(visible).toHaveAttribute('data-risk-text', r);
        const now = (await risk.boundingBox())!;
        expect([now.width, now.height], c).toEqual([box.width, box.height]);
    }
});

test('every 5 minutes is a choice; a refused setting is said', async ({page}) => {
    const panel = await openHistory(page);
    await choice(page, '5min').click();
    await panel.getByRole('button', {name: 'Save'}).first().click();
    await expect(panel.getByText('Saved and applied.')).toBeVisible();
    await expect(choice(page, '5min')).toHaveAttribute('aria-pressed', 'true');
    await page.route(STORE, async (route) => {
        if (route.request().method() !== 'PUT') return route.fallback();
        await route.fulfill({status: 422, json: {error: 'invalid', message: 'the write interval is 5min to 1d'}});
    });
    await choice(page, '24h').click();
    await panel.getByRole('button', {name: 'Save'}).first().click();
    await expect(panel.locator('[data-notice="datastore-save-error"]')).toHaveText('the write interval is 5min to 1d');
});

test('a card system, a file that could not be opened, and the old link of the Log settings', async ({page}) => {
    await answer(page, {platform: 'rpi4', default_mode: 'ram-sync', default_sync_interval: '6h', effective: 'ram-sync', open: false, size: 0, error: 'open /usr/local/etc/occulite/data/occulited.db: read-only file system'});
    // occulited task 161: the History tab's link (a bookmark, an older warning) lands here
    const panel = await openHistory(page, '/system/log?settings=history');
    await expect(page).toHaveURL(/\/system\/storage#datastore$/);
    await expect(choice(page, '6h')).toHaveAttribute('aria-pressed', 'true');
    await expect(panel.locator('[data-ds-risk]')).toContainText('Default of this system: 6 h.');
    await expect(panel.locator('.ds-error')).toHaveText('The database could not be opened, the history is in RAM: open /usr/local/etc/occulite/data/occulited.db: read-only file system');
    await expect(panel.locator('[data-figure="size"]')).toHaveText('—');
    // an interval set by hand outside the list stays a choice of its own
    await page.unrouteAll();
    await answer(page, {platform: 'rpi4', default_mode: 'ram-sync', default_sync_interval: '6h', mode: 'ram-sync', sync_interval: '30min', effective: 'ram-sync'});
    await page.reload();
    await expect(choice(page, '30min')).toHaveText('30 min');
    await expect(choice(page, '30min')).toHaveAttribute('aria-pressed', 'true');
});

// task 195: the history's list - added and removed names, applied at once; a bad name is said
test('the recorded datapoints', async ({page}) => {
    await openHistory(page);
    const list = page.locator('.ds-history');
    await expect(list.locator('[data-figure="series"]')).toHaveText('7');
    await expect(list.locator('[data-figure="datapoints"]')).toHaveText('ACTUAL_TEMPERATURE, HUMIDITY, LEVEL, MOTION, PRESS_SHORT, STATE');
    let body: unknown;
    await page.route('**/api/system/v1/datastore/history', async (route) => {
        if (route.request().method() === 'PUT') body = route.request().postDataJSON();
        await route.fallback();
    });
    await page.locator('#ol-hist-add').fill('door_state, CARBON_DIOXIDE_CONCENTRATION');
    await page.locator('#ol-hist-remove').fill('PRESS_SHORT');
    await list.getByRole('button', {name: 'Save'}).click();
    await expect(list.getByText('Saved and applied.')).toBeVisible();
    expect(body).toEqual({add: ['DOOR_STATE', 'CARBON_DIOXIDE_CONCENTRATION'], remove: ['PRESS_SHORT']});
    await expect(list.locator('[data-figure="datapoints"]')).toHaveText('ACTUAL_TEMPERATURE, CARBON_DIOXIDE_CONCENTRATION, DOOR_STATE, HUMIDITY, LEVEL, MOTION, STATE');
    await page.locator('#ol-hist-add').fill('bad-name');
    await list.getByRole('button', {name: 'Save'}).click();
    await expect(list.locator('.ds-error')).toHaveText('"BAD-NAME" is not a datapoint name (A-Z, 0-9, _)');
});

test('German', async ({page}) => {
    await page.addInitScript(() => localStorage.setItem('ol.language', 'de'));
    const panel = await openHistory(page);
    await expect(page.getByRole('heading', {level: 2, name: 'Verlauf und Gerätewerte'})).toBeVisible();
    await expect(page.locator('[data-setting="datastore-write"] [data-choice]')).toHaveText(['Sofort', '5 min', '15 min', '1 h', '6 h', '24 h', 'Nur beim Herunterfahren']);
    await expect(page.locator('#ds-write-label')).toHaveText('Auf den Systemspeicher schreiben');
    await expect(panel.locator('[data-ds-risk]')).toContainText('Nie Einstellungen oder Namen: Die werden immer sofort geschrieben.');
    await expect(panel.locator('[data-risk-text="immediately"]')).toContainText('wird sofort angehängt, jeweils einige hundert Bytes - die häufigsten Schreibvorgänge');
    await expect(panel.locator('[data-figure="state"]')).toHaveText('34 Datenpunkte');
    await expect(panel.getByText('Gerätewerte', {exact: true})).toBeVisible();
    await expect(page.getByRole('heading', {name: 'Aufgezeichnete Datenpunkte'})).toBeVisible();
    // the row of choices wraps on a phone: nothing wider than the window
    expect(await fitsWindow(page)).toBe(true);
});

// task 228, phase 4: where the file is, with the location picker - the system storage only, in a
// folder inside etc/occulite; a share never, said why (a stick takes a copy: task 229, below)
test('where the file is: the location picker, local only', async ({page}) => {
    const bodies: Record<string, unknown>[] = [];
    await page.route(STORE, async (route: Route) => {
        if (route.request().method() !== 'PUT') return route.fallback();
        const body = route.request().postDataJSON() as Record<string, unknown>;
        bodies.push(body);
        const response = await route.fetch();
        await route.fulfill({response});
    });
    const panel = await openHistory(page);
    const where = panel.locator('[data-store-location]');
    await expect(where.locator('[data-location-button]')).toContainText('System storage (userfs)');
    await expect(where.locator('[data-location-folder]')).toHaveValue('etc/occulite/data');
    await where.locator('[data-location-button]').click();
    await expect(where.locator('[data-location="usb:BACKUP"]')).toContainText('Takes a copy only: the database stays on the system storage and a copy goes to the stick once a day and when the system service stops.');
    await expect(where.locator('[data-location="share:nas"]')).toHaveAttribute('aria-disabled', 'true');
    await expect(where.locator('[data-location="share:nas"] [data-why]')).toContainText('Never on a network share: the database maps its file into memory');
    await where.locator('[data-location="share:nas"]').click({force: true});
    await expect(where.locator('[data-location-button]')).toContainText('System storage (userfs)');
    await page.keyboard.press('Escape');
    await expect(where.locator('[data-location-list]')).toHaveCount(0);
    // a folder outside etc/occulite: said, and Save waits
    await where.locator('[data-location-folder]').fill('var/db');
    await expect(where.locator('[data-folder-problem]')).toHaveText('On the system storage the folder is etc/occulite or below it.');
    await expect(panel.locator('[data-action="save-datastore"]')).toBeDisabled();
    await where.locator('[data-location-folder]').fill('etc/occulite/db2');
    await panel.locator('[data-action="save-datastore"]').click();
    await expect.poll(() => bodies.length).toBe(1);
    expect(bodies[0]).toMatchObject({location: 'userfs:etc/occulite/db2'});
    // back to the default folder: the empty setting, as before
    await where.locator('[data-location-folder]').fill('etc/occulite/data');
    await panel.locator('[data-action="save-datastore"]').click();
    await expect.poll(() => bodies.length).toBe(2);
    expect(bodies[1]).toMatchObject({location: ''});
});

// task 229: a USB stick takes a copy of ram-sync's file - choosing it switches to an interval
// (immediately and only at shutdown are not offered), the answer shows the last copy, and a stick that is not plugged in
// is said
test('a USB stick takes a copy: ram-sync only, the last copy, a missing stick', async ({page}) => {
    const bodies: Record<string, unknown>[] = [];
    await page.route(STORE, async (route: Route) => {
        if (route.request().method() !== 'PUT') return route.fallback();
        bodies.push(route.request().postDataJSON() as Record<string, unknown>);
        await route.fallback();
    });
    const panel = await openHistory(page);
    const where = panel.locator('[data-store-location]');
    await where.locator('[data-location-button]').click();
    await where.locator('[data-location="usb:BACKUP"]').click();
    await expect(where.locator('[data-location-folder]')).toHaveValue('occulited');
    // the VM's default (immediately) is no choice with a stick: its default interval is taken
    await expect(choice(page, '1h')).toHaveAttribute('aria-pressed', 'true');
    await expect(choice(page, 'immediately')).toBeDisabled();
    await expect(choice(page, 'shutdown')).toBeDisabled();
    await panel.locator('[data-action="save-datastore"]').click();
    await expect.poll(() => bodies.length).toBe(1);
    expect(bodies[0]).toMatchObject({mode: 'ram-sync', sync_interval: '1h', location: 'usb:BACKUP/occulited'});
    await expect(panel.locator('[data-store-copy] dt')).toHaveText('Copy on the stick BACKUP');
    await expect(panel.locator('[data-figure="last-copy"]')).not.toHaveText('none yet');
    await expect(panel.locator('[data-copy-missing]')).toHaveCount(0);
});

test('the stick of the copy is not plugged in, and a copy that failed', async ({page}) => {
    await answer(page, {mode: 'ram-sync', effective: 'ram-sync', location: 'usb:LOGSTICK/occulited', copy: {label: 'LOGSTICK', folder: 'occulited', present: false, last_copy: null, last_error: 'the stick is read-only'}});
    const panel = await openHistory(page);
    await expect(panel.locator('[data-copy-missing]')).toHaveText('The USB stick LOGSTICK is not plugged in: the history stays on the userfs, and the copy goes to the stick once it is back.');
    await expect(panel.locator('[data-copy-error]')).toHaveText('The last copy to the USB stick failed: the stick is read-only');
    await expect(panel.locator('[data-figure="last-copy"]')).toHaveText('none yet');
});

// occulited task 196: the Status page's radio and system histories, each switched apart beside the choice
test('the radio and the system history switched off and on, each apart', async ({page}) => {
    const panel = await openHistory(page);
    const radio = page.locator('#ol-ds-radio');
    const system = page.locator('#ol-ds-system');
    await expect(radio).toBeChecked();
    await expect(system).toBeChecked();
    await page.locator('label[for="ol-ds-system"]').getByRole('button').click();
    await expect(page.getByText(/load, memory and processor temperature of the system/)).toBeVisible();
    await page.keyboard.press('Escape');
    let body: Record<string, unknown> = {};
    await page.route(STORE, async (route) => {
        if (route.request().method() === 'PUT') body = route.request().postDataJSON();
        await route.fallback();
    });
    await radio.uncheck();
    await panel.locator('[data-action="save-datastore"]').click();
    await expect(panel.getByText('Saved and applied.')).toBeVisible();
    expect(body.radio_history).toBe(false);
    expect(body.system_history).toBe(true);
    await expect(radio).not.toBeChecked();
    await expect(system).toBeChecked();
    await system.uncheck();
    await radio.check();
    await panel.locator('[data-action="save-datastore"]').click();
    await expect.poll(() => body.system_history).toBe(false);
    expect(body.radio_history).toBe(true);
});
