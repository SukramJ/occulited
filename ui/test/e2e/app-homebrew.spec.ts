import {type Page} from '@playwright/test';
import {expect, test} from './fixtures';

// occulited task 201: the homebrew devices' channels (their real descriptions, from OpenCCU-Base#414; the stub's
// HB_CHANNELS) on the existing tiles - a fan as a dimmer, the window opener as a blind, the garage door's opener as a
// door opener and its state as a contact, the IR receiver's key as a key, the pet flap's state with its value's name.
const HB = 'BidCos-RF.';
const ROOM: Record<string, string> = {
    'HBF0000001:1': 'Lüfter', 'HBW0000001:1': 'Fensterantrieb', 'HBG0000001:2': 'Garagentor', 'HBG0000001:3': 'Garagentor Öffner',
    'HBR0000001:1': 'IR-Taste', 'HBP0000001:1': 'Katzenklappe',
};

async function open(page: Page, baseURL: string, lang: 'en' | 'de' = 'en') {
    await page.addInitScript((l) => localStorage.setItem('ol.language', l), lang);
    await page.context().addCookies([{name: 'stub-app', value: `hb-${Math.random().toString(36).slice(2)}`, url: baseURL}, {name: 'stub-hb', value: '1', url: baseURL}]);
    await page.route('**/api/meta/v1/snapshot', async (r) => {
        const res = await r.fetch();
        const json = await res.json();
        json.enums.rooms.tree.push({id: 'hb', name: 'Homebrew'});
        for (const [a, name] of Object.entries(ROOM)) json.objects[HB + a] = {name, enums: ['rooms/hb'], meta: {}};
        await r.fulfill({response: res, json});
    });
    await page.goto('/app/e/rooms/hb');
    await expect(page.locator('[data-app-tile]')).toHaveCount(Object.keys(ROOM).length);
}
const tile = (page: Page, a: string) => page.locator(`[data-app-tile="${HB}${a}"]`);

test('the homebrew channels get the tiles of their kind', async ({page, baseURL}) => {
    await open(page, baseURL!);
    await expect(tile(page, 'HBF0000001:1')).toHaveAttribute('data-app-widget', 'dimmer');
    await expect(tile(page, 'HBF0000001:1').locator('[data-app-state]')).toHaveText('On · 40 %');
    await expect(tile(page, 'HBW0000001:1')).toHaveAttribute('data-app-widget', 'blind');
    await expect(tile(page, 'HBW0000001:1').locator('[data-app-state]')).toHaveText('50 % open');
    await expect(tile(page, 'HBG0000001:3')).toHaveAttribute('data-app-widget', 'door');
    await expect(tile(page, 'HBG0000001:2')).toHaveAttribute('data-app-widget', 'contact');
    await expect(tile(page, 'HBG0000001:2').locator('[data-app-state]')).toHaveText('Closed');
    await expect(tile(page, 'HBR0000001:1')).toHaveAttribute('data-app-widget', 'button');
    await expect(tile(page, 'HBP0000001:1')).toHaveAttribute('data-app-widget', 'state');
    await expect(tile(page, 'HBP0000001:1').locator('[data-app-state]')).toHaveText('Open inwards');
    await expect(tile(page, 'HBP0000001:1')).toHaveAttribute('data-app-tone', 'on');
});

test('the IR key is pressed from its disc, the fan switched off from its own', async ({page, baseURL}) => {
    await open(page, baseURL!);
    const writes: unknown[] = [];
    page.on('request', (r) => {
        if (r.method() === 'POST' && r.url().includes('/api/rpc/v1/json/BidCos-RF')) writes.push(...(JSON.parse(r.postData() ?? '[]') as {method: string; params: unknown[]}[]).filter((c) => c.method === 'setValue').map((c) => c.params));
    });
    await tile(page, 'HBR0000001:1').locator('[data-app-act]').click();
    await expect.poll(() => writes).toContainEqual(['HBR0000001:1', 'PRESS_SHORT', true]);
    await tile(page, 'HBF0000001:1').locator('[data-app-act]').click();
    await expect.poll(() => writes).toContainEqual(['HBF0000001:1', 'LEVEL', {double: 0}]);
    await expect(tile(page, 'HBF0000001:1').locator('[data-app-state]')).toHaveText('Off');
});

test('in German: the pet flap\'s state, and a tile keeps its box when the state changes', async ({page, baseURL}) => {
    await open(page, baseURL!, 'de');
    const flap = tile(page, 'HBP0000001:1');
    await expect(flap.locator('[data-app-state]')).toHaveText('Nach innen offen');
    const before = await flap.boundingBox();
    const r = await page.request.post('/api/rpc/v1/json/BidCos-RF', {headers: {'X-Occulite-Request': '1'}, data: [{jsonrpc: '2.0', id: 1, method: 'setValue', params: ['HBP0000001:1', 'STATE', 0]}]});
    expect(r.ok()).toBe(true);
    await expect(flap.locator('[data-app-state]')).toHaveText('Geschlossen');
    await expect(flap).toHaveAttribute('data-app-tone', '');
    expect(await flap.boundingBox()).toEqual(before);
});
