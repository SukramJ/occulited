import {expect, test} from '@playwright/test';

// occulited task 192 (maintainer, 2026-11-28): the shell's Permissions-Policy gives geolocation to its own origin, and
// the addon frames get it with allow="geolocation" - an addon page such as Logic's map asks for the browser's location
// (same origin through lighttpd). Nothing broader: the policy names no other origin.

test('the addon frames may ask for the location; the policy gives it to this origin alone', async ({page, baseURL}) => {
    await page.context().grantPermissions(['geolocation'], {origin: baseURL!});
    await page.context().setGeolocation({latitude: 52.52, longitude: 13.405});
    await page.context().addCookies([{name: 'stub-nav-page', value: '1', url: baseURL!}]);
    const home = await page.goto('/');
    expect(home?.headers()['permissions-policy'] ?? '').toContain('geolocation=(self)');

    await page.goto('/nav/manual');
    await expect(page.locator('iframe.ol-frame[data-addon="manual"]')).toHaveAttribute('allow', 'geolocation');

    await page.goto('/nav/red');
    const red = page.locator('iframe.ol-kept-frame[src^="/addons/red/"]');
    await expect(red).toHaveAttribute('allow', 'geolocation');
    await expect(red).toBeVisible();
    // the kept frontend asks, as Logic's location button does, and gets the browser's position
    const got = await red.evaluate(
        (f: HTMLIFrameElement) =>
            new Promise<string>((resolve) => {
                const w = f.contentWindow as Window;
                w.navigator.geolocation.getCurrentPosition(
                    (p) => resolve(`${p.coords.latitude},${p.coords.longitude}`),
                    (e) => resolve(`error ${e.code}`),
                    {timeout: 5000},
                );
            }),
    );
    expect(got).toBe('52.52,13.405');
});
