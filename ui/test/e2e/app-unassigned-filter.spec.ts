import {type Page} from '@playwright/test';
import {expect, test} from './fixtures';

// occulited task 194 (maintainer, 2026-11-28): the unassigned list gets a text filter, kept in the URL (?q=), and a
// checkbox for an interface's system variables and programs (the stub's "Logic", test/stub/server.mjs LOGIC) - shown
// only where the list has some, off by default and remembered beside the other checkboxes.
const GARDEN = 'HmIP-RF.000D41:1';
const CELLAR = 'HmIP-RF.000D41:2';
const VARS: Record<string, string> = {'Logic.var-regen:1': 'Regen', 'Logic.var-anwesend:1': 'Anwesenheit'};
const PROGRAMS: Record<string, string> = {'Logic.prg-markise:1': 'Markise bei Regen einfahren'};
const HIDDEN: Record<string, string> = {'Logic.var-versteckt:1': 'Versteckt'};
const LOGIC = [...Object.keys(VARS), ...Object.keys(PROGRAMS)];

async function open(page: Page, baseURL: string, opt: {logic?: boolean; path?: string} = {}) {
    await page.context().addCookies([{name: 'stub-app', value: `filter-${Math.random().toString(36).slice(2)}`, url: baseURL}]);
    await page.route('**/api/meta/v1/snapshot', async (r) => {
        const res = await r.fetch();
        const json = await res.json();
        json.objects[GARDEN] = {name: 'Gartenlicht', enums: [], meta: {}};
        json.objects[CELLAR] = {name: 'Kellerlicht', enums: [], meta: {}};
        if (opt.logic !== false) {
            for (const [ref, name] of Object.entries({...VARS, ...PROGRAMS, ...HIDDEN})) {
                json.objects[ref] = {name, enums: [], meta: {}};
                json.objects[ref.replace(/:1$/, '')] = {name, enums: [], meta: {}};
                json.objects[ref.replace(/:1$/, ':0')] = {name: `${name}:0`, enums: [], meta: {}};
            }
        }
        await r.fulfill({response: res, json});
    });
    await page.goto(opt.path ?? '/app/unassigned');
    // the list is read: a filtered link shows what it lets through, the plain list the garden light
    await expect(page.locator(`[data-app-tile="${opt.path?.includes('q=') ? CELLAR : GARDEN}"]`)).toBeVisible();
}
const tile = (page: Page, ref: string) => page.locator(`[data-app-tile="${ref}"]`);

test('Logic\'s variables and programs: behind their checkbox, off by default, remembered; the invisible ones within them', async ({page, baseURL}) => {
    await open(page, baseURL!);
    const logic = page.locator('[data-app-show-logic]');
    await expect(logic).toBeVisible();
    await expect(logic).not.toBeChecked();
    for (const ref of LOGIC) await expect(tile(page, ref)).toHaveCount(0);
    // the invisible objects' checkbox belongs to them: in its place, but not to be ticked while they are left out
    await expect(page.locator('[data-app-show-invisible]')).toBeDisabled();
    const before = await page.locator('[data-app-unassigned-show]').boundingBox();
    await logic.check();
    for (const ref of LOGIC) await expect(tile(page, ref)).toBeVisible();
    await expect(page.locator('[data-app-show-invisible]')).toBeEnabled();
    for (const ref of Object.keys(HIDDEN)) await expect(tile(page, ref)).toHaveCount(0);
    expect(await page.locator('[data-app-unassigned-show]').boundingBox()).toEqual(before);
    expect(JSON.parse((await page.evaluate(() => localStorage.getItem('ol.app.unassigned')))!)).toEqual({channels: false, keys: false, invisible: false, logic: true});
    await page.reload();
    await expect(page.locator('[data-app-show-logic]')).toBeChecked();
    for (const ref of LOGIC) await expect(tile(page, ref)).toBeVisible();
    await page.locator('[data-app-show-logic]').uncheck();
    for (const ref of LOGIC) await expect(tile(page, ref)).toHaveCount(0);
    await expect(tile(page, GARDEN)).toBeVisible();
});

test('no Logic checkbox where the list has no variables or programs', async ({page, baseURL}) => {
    await open(page, baseURL!, {logic: false});
    await expect(page.locator('[data-app-filter]')).toBeVisible();
    await expect(page.locator('[data-app-show-logic]')).toHaveCount(0);
});

test('the filter: every word in the name, in the URL, through a reload; nothing that matches is said', async ({page, baseURL}) => {
    await open(page, baseURL!);
    await page.locator('[data-app-show-logic]').check();
    const filter = page.locator('[data-app-filter]');
    await filter.fill('regen');
    await expect(tile(page, 'Logic.var-regen:1')).toBeVisible();
    await expect(tile(page, 'Logic.prg-markise:1')).toBeVisible();
    for (const ref of [GARDEN, CELLAR, 'Logic.var-anwesend:1']) await expect(tile(page, ref)).toHaveCount(0);
    await expect(page).toHaveURL(/\/app\/unassigned\?q=regen$/);
    // two words: both must be there
    await filter.fill('regen markise');
    await expect(tile(page, 'Logic.prg-markise:1')).toBeVisible();
    await expect(tile(page, 'Logic.var-regen:1')).toHaveCount(0);
    // the address matches too
    await filter.fill('000D41');
    await expect(tile(page, GARDEN)).toBeVisible();
    await expect(tile(page, CELLAR)).toBeVisible();
    await expect(tile(page, 'Logic.var-regen:1')).toHaveCount(0);
    await page.reload();
    await expect(page.locator('[data-app-filter]')).toHaveValue('000D41');
    await expect(tile(page, 'Logic.var-regen:1')).toHaveCount(0);
    await page.locator('[data-app-filter]').fill('nichts dergleichen');
    await expect(page.locator('[data-app-empty="filter"]')).toHaveText('Nothing matches the filter.');
    await page.locator('[data-app-filter]').fill('');
    await expect(page).toHaveURL(/\/app\/unassigned$/);
    await expect(tile(page, CELLAR)).toBeVisible();
});

test('a link with ?q= opens the list filtered; a room has no filter', async ({page, baseURL}) => {
    await open(page, baseURL!, {path: '/app/unassigned?q=keller'});
    await expect(page.locator('[data-app-filter]')).toHaveValue('keller');
    await expect(tile(page, CELLAR)).toBeVisible();
    await expect(tile(page, GARDEN)).toHaveCount(0);
    await page.goto('/app/e/rooms/wohnzimmer');
    await expect(page.locator('[data-app-filter]')).toHaveCount(0);
});

test('German', async ({page, baseURL}) => {
    await page.addInitScript(() => localStorage.setItem('ol.language', 'de'));
    await open(page, baseURL!);
    await expect(page.locator('[data-app-unassigned-show]')).toContainText('Logic-Programme und Systemvariablen anzeigen');
    await expect(page.locator('[data-app-filter]')).toHaveAttribute('placeholder', 'Filter');
    await page.locator('[data-app-filter]').fill('nichts dergleichen');
    await expect(page.locator('[data-app-empty="filter"]')).toHaveText('Nichts passt zum Filter.');
});
