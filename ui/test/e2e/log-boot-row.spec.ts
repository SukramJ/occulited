import {expect, test, type Page, type Route} from '@playwright/test';

// occulited B-227: the boot's menu is in the filter row from the first frame - disabled while
// GET /boots has not answered - so nothing in the row moves when the list arrives (on a busy
// system that took seconds, and the text filter shrank under the reader's eyes).

const BOOTS = /\/api\/system\/v1\/boots(\?|$)/;

async function holdBoots(page: Page): Promise<() => Promise<void>> {
    const held: Route[] = [];
    let open = false;
    await page.route(BOOTS, (route) => (open ? route.continue() : void held.push(route)));
    return async () => {
        open = true;
        for (const r of held.splice(0)) await r.continue().catch(() => {});
    };
}

/** the boxes of the filter row and of what is in it, to a tenth of a pixel */
async function row(page: Page): Promise<number[][]> {
    return page.evaluate(() =>
        ['.lg-head', '.lg-head .ol-search', '.lg-boot', '.lg-boot .lg-menu-btn', '.lg-download', '.lg-panel'].map((sel) => {
            const b = document.querySelector(sel)!.getBoundingClientRect();
            return [b.left, b.top, b.width, b.height].map((v) => Math.round(v * 10) / 10);
        }),
    );
}

function same(a: number[][], b: number[][]) {
    a.forEach((box, i) => box.forEach((v, k) => expect(Math.abs(v - b[i][k]), `box ${i} value ${k}: ${v} vs ${b[i][k]}`).toBeLessThanOrEqual(0.5)));
}

for (const lang of ['en', 'de'] as const) {
    test(`the row keeps its boxes while the boot list loads (${lang})`, async ({page}) => {
        if (lang === 'de') await page.addInitScript(() => localStorage.setItem('ol.language', 'de'));
        const release = await holdBoots(page);
        await page.goto('/system/log');
        await expect(page.locator('.lg-box .ol-line').first()).toBeVisible();
        const button = page.locator('.lg-boot .lg-menu-btn');
        await expect(button).toBeVisible();
        await expect(button).toBeDisabled();
        await expect(button).toHaveAttribute('data-boots', 'loading');
        await expect(button).toContainText(lang === 'de' ? 'Systemstart: alle Systemstarts' : 'Boot: all boots');
        const before = await row(page);
        await release();
        await expect(button).toHaveAttribute('data-boots', 'loaded');
        await expect(button).toBeEnabled();
        same(await row(page), before);
        // and the menu works once the list is there
        await button.click();
        await expect(page.locator('.lg-boot .lg-menu-pop')).toBeVisible();
    });
}

test('this boot chosen by the route: the same box before and after the list', async ({page}) => {
    const release = await holdBoots(page);
    await page.goto('/system/log?boot=0');
    await expect(page.locator('.lg-box .ol-line').first()).toBeVisible();
    const button = page.locator('.lg-boot .lg-menu-btn');
    await expect(button).toContainText('Boot: this boot');
    const before = await row(page);
    await release();
    await expect(button).toHaveAttribute('data-boots', 'loaded');
    same(await row(page), before);
});

test('a list that fails leaves the menu disabled in its place', async ({page}) => {
    await page.route(BOOTS, (route) => route.fulfill({status: 502, body: 'no'}));
    await page.goto('/system/log');
    await expect(page.locator('.lg-box .ol-line').first()).toBeVisible();
    await expect(page.locator('.lg-boot .lg-menu-btn')).toBeDisabled();
});
