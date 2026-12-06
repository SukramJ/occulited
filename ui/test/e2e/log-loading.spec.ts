import {expect, test, type Page, type Route} from '@playwright/test';

// occulited B-223: a filter, a unit or a boot chosen says at once that its lines are loading -
// the lines of the filter before stay, dimmed, under a running light and "Loading…"; nothing in
// the page changes its size; the request of a filter the page has moved on from is dropped; a
// failed load says so and offers to ask again. The first page is the small one (200 entries).

const LOG = /\/api\/system\/v1\/log\?/;

/** holds every /log request until release() */
async function hold(page: Page): Promise<{release: () => Promise<void>; urls: string[]}> {
    const held: Route[] = [];
    const urls: string[] = [];
    let open = false;
    await page.route(LOG, async (route) => {
        urls.push(new URL(route.request().url()).search);
        if (open) return route.continue();
        held.push(route);
    });
    return {
        urls,
        release: async () => {
            open = true;
            for (const r of held.splice(0)) await r.continue().catch(() => {});
        },
    };
}

async function openLog(page: Page, url = '/system/log') {
    await page.goto(url);
    await expect(page.locator('.lg-box .ol-line').first()).toBeVisible();
    await expect(page.locator('.lg-view')).toHaveAttribute('aria-busy', 'false');
}

/** the boxes that must not move while a filter loads */
async function geometry(page: Page): Promise<string> {
    return page.evaluate(() =>
        ['.lg-panel', '.lg-box', '.lg-jump-top', '.lg-jump-bottom']
            .map((sel) => {
                const b = document.querySelector(sel)!.getBoundingClientRect();
                return `${sel} ${[b.left, b.top, b.width, b.height].map((v) => Math.round(v * 10) / 10).join(',')}`;
            })
            .join(' | '),
    );
}

async function unit(page: Page, name: string) {
    await page.evaluate((name) => {
        history.pushState({}, '', `/system/log?unit=${name}`);
        dispatchEvent(new PopStateEvent('popstate'));
    }, name);
}

test('a unit chosen: loading from the first moment, the old lines dimmed, nothing moves', async ({page}) => {
    await openLog(page);
    const before = await geometry(page);
    const rows = await page.locator('.lg-box .ol-line').count();
    const h = await hold(page);
    await unit(page, 'rfd');
    const view = page.locator('.lg-view');
    await expect(view).toHaveClass(/lg-busy/);
    await expect(view).toHaveAttribute('aria-busy', 'true');
    const word = page.locator('[data-log-loading]');
    await expect(word).toHaveAttribute('data-log-loading', 'on');
    await expect(word).toHaveText('Loading…');
    await expect(word).toBeVisible();
    await expect(page.locator('.lg-loadbar')).toBeVisible();
    // the lines of the filter before are still there, dimmed
    expect(await page.locator('.lg-box .ol-line').count()).toBe(rows);
    await expect.poll(() => page.locator('.lg-box').evaluate((el) => Number(getComputedStyle(el).opacity))).toBeLessThan(0.6);
    expect(await geometry(page)).toBe(before);
    // the first page is the small one
    expect(h.urls.at(-1)).toContain('limit=200');
    expect(h.urls.at(-1)).toContain('unit=rfd');

    await h.release();
    await expect(view).toHaveAttribute('aria-busy', 'false');
    await expect(view).not.toHaveClass(/lg-busy/);
    await expect(word).toHaveAttribute('data-log-loading', 'off');
    await expect(word).toBeHidden();
    await expect(page.locator('.lg-loadbar')).toBeHidden();
    await expect.poll(() => page.locator('.lg-box').evaluate((el) => Number(getComputedStyle(el).opacity))).toBe(1);
    expect(await geometry(page)).toBe(before);
});

test('a filter chosen while another loads: the request before is dropped, the newest one counts', async ({page}) => {
    await openLog(page);
    const failed: string[] = [];
    page.on('requestfailed', (r) => {
        if (LOG.test(r.url())) failed.push(new URL(r.url()).search);
    });
    const h = await hold(page);
    await unit(page, 'rfd');
    await expect.poll(() => h.urls.length).toBe(1);
    await unit(page, 'hmipserver');
    await expect.poll(() => h.urls.length).toBe(2);
    // the first one is aborted by the page, not waited for
    await expect.poll(() => failed.length).toBe(1);
    expect(failed[0]).toContain('unit=rfd');
    await expect(page.locator('.lg-view')).toHaveAttribute('aria-busy', 'true');
    await h.release();
    await expect(page.locator('.lg-view')).toHaveAttribute('aria-busy', 'false');
    await expect(page).toHaveURL(/unit=hmipserver/);
    await expect(page.locator('.lg-box .ol-line').first()).toBeVisible();
});

test('a load that fails says so and asks again on request', async ({page}) => {
    await openLog(page);
    let fail = true;
    await page.route(LOG, (route) => (fail ? route.fulfill({status: 502, contentType: 'application/json', body: JSON.stringify({error: 'bad-gateway', message: 'the system did not answer'})}) : route.continue()));
    await unit(page, 'rfd');
    const state = page.locator('.lg-failed');
    await expect(state.locator('.ol-notice.error')).toHaveText('the system did not answer');
    // the lines of the filter before are not passed off as this one's
    await expect(page.locator('.lg-box')).toHaveCount(0);
    const retry = state.locator('[data-log-retry]');
    await expect(retry).toHaveText('Try again');
    fail = false;
    await retry.click();
    await expect(page.locator('.lg-box .ol-line').first()).toBeVisible();
    await expect(state).toHaveCount(0);
});

test('from the Services page\'s Log button: one request, for that unit', async ({page}) => {
    await openLog(page);
    await page.evaluate(() => {
        history.pushState({}, '', '/system/services');
        dispatchEvent(new PopStateEvent('popstate'));
    });
    const button = page.locator('a.ol-logbtn[href*="unit=rfd"]').first();
    await expect(button).toBeVisible();
    const h = await hold(page);
    await button.click();
    await expect(page).toHaveURL(/\/system\/log\?unit=rfd/);
    await expect(page.locator('.lg-view')).toHaveAttribute('aria-busy', 'true');
    await expect(page.locator('[data-log-loading]')).toHaveText('Loading…');
    await h.release();
    await expect(page.locator('.lg-view')).toHaveAttribute('aria-busy', 'false');
    // the page came back with another unit: the route's load alone, not one for the filter before too
    expect(h.urls.length).toBe(1);
    expect(h.urls[0]).toContain('unit=rfd');
});

test('the first visit loads without lines to dim', async ({page}) => {
    const h = await hold(page);
    await page.goto('/system/log?unit=rfd');
    await expect(page.locator('.lg-state [data-loading]')).toHaveText('Loading…');
    await h.release();
    await expect(page.locator('.lg-box .ol-line').first()).toBeVisible();
});

test('in German', async ({page}) => {
    await page.addInitScript(() => localStorage.setItem('ol.language', 'de'));
    await openLog(page);
    const h = await hold(page);
    await unit(page, 'rfd');
    await expect(page.locator('[data-log-loading]')).toHaveText('Lädt…');
    await h.release();
    await expect(page.locator('.lg-view')).toHaveAttribute('aria-busy', 'false');
    await page.unroute(LOG);
    await page.route(LOG, (route) => route.fulfill({status: 502, contentType: 'application/json', body: JSON.stringify({error: 'bad-gateway', message: 'keine Antwort'})}));
    await unit(page, 'hmipserver');
    await expect(page.locator('[data-log-retry]')).toHaveText('Erneut versuchen');
});
