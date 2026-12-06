import type {Page} from '@playwright/test';
import {expect, test} from '@playwright/test';

// occulited task 224: suppressing service messages on the Status page. The stub's view (stub-servicemsg=suppress):
// an HmIP device (00010000000D01: UNREACH, LOW_BAT - its interface suppresses by itself, so a permanently
// suppressed message is gone and its state unknown) and a BidCos device (JEQ9000003: UNREACH with
// STICKY_UNREACH, LOWBAT - the system's rule, whose message stays known). stub-suppress=<id> keeps what one
// test suppressed; an id that begins with preset starts with an HmIP suppression, an inactive rule and a
// rule of a device that is gone.

// B-222: a box that keeps its place, compared to half a pixel - layout lands on sub-pixel values
// (517.97 for 518 once), as the other no-resize checks compare
function sameBox(got: {x: number; y: number; width: number; height: number} | null, want: {x: number; y: number; width: number; height: number} | null) {
    expect(got).not.toBeNull();
    expect(want).not.toBeNull();
    for (const k of ['x', 'y', 'width', 'height'] as const) expect(got![k], k).toBeCloseTo(want![k], 0);
}

async function open(page: Page, baseURL: string, extra: Record<string, string> = {}, preset = false) {
    const id = `${preset ? 'preset' : 't'}-${Math.random().toString(36).slice(2)}`;
    await page.context().addCookies([{name: 'stub-servicemsg', value: 'suppress', url: baseURL}, {name: 'stub-suppress', value: id, url: baseURL}, ...Object.entries(extra).map(([name, value]) => ({name, value, url: baseURL}))]);
    // a native dialog would be a bug: the shell's own modal asks
    page.on('dialog', (d) => {
        throw new Error(`a native dialog: ${d.message()}`);
    });
    await page.goto('/');
    const card = page.locator('[data-service-messages]');
    await expect(card).toBeVisible();
    return card;
}

function posts(page: Page) {
    const seen: {path: string; body: unknown}[] = [];
    page.on('request', (r) => {
        if (r.method() === 'POST' && r.url().includes('/service-messages/')) seen.push({path: new URL(r.url()).pathname.split('/').pop()!, body: r.postDataJSON()});
    });
    return seen;
}

const count = (page: Page) => page.locator('h2#service-messages .sm-count');
const pill = (card: ReturnType<Page['locator']>) => card.locator('[data-filter="suppressed"]');

test('a rule: one message until it is unsuppressed - it leaves the list and the count, and is shown as suppressed with its state', async ({page, baseURL}) => {
    const card = await open(page, baseURL!);
    const sent = posts(page);
    await expect(count(page)).toHaveAttribute('data-count', '2');
    await expect(pill(card)).toHaveCount(0);
    await card.locator('[data-all]').click();
    // the sticky twin has no button of its own: it is confirmed, and goes with its cause's rule
    await expect(card.locator('[data-suppress="JEQ9000003:0:STICKY_UNREACH"]')).toHaveCount(0);
    await card.locator('[data-suppress="JEQ9000003:0:LOWBAT"]').click();
    const dialog = page.getByRole('dialog');
    await expect(dialog).toContainText('Suppress message');
    await expect(dialog).toContainText('“Low battery” of Fenster Flur');
    // the defaults: this message, permanently; the consequence of the system's rule
    await expect(dialog.locator('[data-suppress-scope="one"]')).toBeChecked();
    await expect(dialog.locator('[data-suppress-duration="permanent"]')).toBeChecked();
    await expect(dialog.locator('[data-suppress-dialog]')).toHaveAttribute('data-mechanism', 'rule');
    await expect(dialog.locator('[data-suppress-effect] p:not(.sm-ask-hidden)')).toContainText('shows it only here under “Suppressed”');
    // cancelled: nothing is sent
    await dialog.locator('[data-suppress-cancel]').click();
    await expect(page.getByRole('dialog')).toHaveCount(0);
    expect(sent).toEqual([]);
    await card.locator('[data-suppress="JEQ9000003:0:LOWBAT"]').click();
    await page.getByRole('dialog').locator('[data-suppress-confirm]').click();
    await expect(page.getByRole('dialog')).toHaveCount(0);
    expect(sent).toEqual([{path: 'suppress', body: {interface: 'BidCos-RF', address: 'JEQ9000003', channel: '0', key: 'LOWBAT', until_clear: false}}]);
    // the message is gone from the list; the device is still there with its other message
    await expect(card.locator('[data-message="JEQ9000003:0:LOWBAT"]')).toHaveCount(0);
    await expect(card.locator('[data-message="JEQ9000003:0:UNREACH"]')).toBeVisible();
    await expect(count(page)).toHaveAttribute('data-count', '2');
    // the pill counts the suppression; it opens the section, "Show all" does not
    await expect(pill(card)).toHaveText('Suppressed · 1');
    await expect(pill(card)).toHaveAttribute('aria-label', '1 suppressed');
    await expect(card.locator('[data-suppressed-list]')).toHaveCount(0);
    await pill(card).click();
    const row = card.locator('[data-suppressed="JEQ9000003:0:LOWBAT"]');
    await expect(row).toHaveAttribute('data-mechanism', 'rule');
    await expect(row).toHaveAttribute('data-status', 'active');
    await expect(row.locator('.sm-text')).toHaveText('Low battery');
    await expect(row.locator('[data-suppressed-status]')).toContainText('since');
    // a dashed hairline, not colour alone
    await expect(row.locator('.sm-chip')).toHaveCSS('border-top-style', 'dashed');
    // lifted without a question: the message is back, the pill gone
    await row.locator('[data-unsuppress]').click();
    await expect(card.locator('[data-message="JEQ9000003:0:LOWBAT"]')).toBeVisible();
    await expect(pill(card)).toHaveCount(0);
    expect(sent[1]).toEqual({path: 'unsuppress', body: {interface: 'BidCos-RF', address: 'JEQ9000003', channel: '0', key: 'LOWBAT'}});
});

test('a rule on a message covers its sticky twin; until the message is gone says so', async ({page, baseURL}) => {
    const card = await open(page, baseURL!);
    const sent = posts(page);
    await card.locator('[data-all]').click();
    await card.locator('[data-suppress="JEQ9000003:0:UNREACH"]').click();
    const dialog = page.getByRole('dialog');
    await dialog.locator('[data-suppress-duration="until"]').check();
    await expect(dialog.locator('[data-suppress-dialog]')).toHaveAttribute('data-mechanism', 'rule');
    await dialog.locator('[data-suppress-confirm]').click();
    expect(sent[0]).toEqual({path: 'suppress', body: {interface: 'BidCos-RF', address: 'JEQ9000003', channel: '0', key: 'UNREACH', until_clear: true}});
    await expect(card.locator('[data-message="JEQ9000003:0:UNREACH"]')).toHaveCount(0);
    await expect(card.locator('[data-message="JEQ9000003:0:STICKY_UNREACH"]')).toHaveCount(0);
    await expect(card.locator('[data-message="JEQ9000003:0:LOWBAT"]')).toBeVisible();
    await pill(card).click();
    const row = card.locator('[data-suppressed="JEQ9000003:0:UNREACH"]');
    await expect(row).toHaveAttribute('data-status', 'until');
    await expect(row.locator('[data-suppressed-status]')).toHaveText('until the message is gone');
});

test('the HmIP interface suppresses by itself: the dialog says what that means, and the state is unknown afterwards', async ({page, baseURL}) => {
    const card = await open(page, baseURL!);
    const sent = posts(page);
    await card.locator('[data-all]').click();
    await card.locator('[data-suppress="00010000000D01:0:LOW_BAT"]').click();
    const dialog = page.getByRole('dialog');
    await expect(dialog.locator('[data-suppress-dialog]')).toHaveAttribute('data-mechanism', 'interface');
    await expect(dialog.locator('[data-suppress-effect] p:not(.sm-ask-hidden)')).toContainText('The HmIP interface then reports the state to no application');
    // until gone is the system's rule on HmIP too - and the dialog keeps its size when the text changes
    const before = await dialog.boundingBox();
    await dialog.locator('[data-suppress-duration="until"]').check();
    await expect(dialog.locator('[data-suppress-dialog]')).toHaveAttribute('data-mechanism', 'rule');
    sameBox(await dialog.boundingBox(), before);
    await dialog.locator('[data-suppress-duration="permanent"]').check();
    await dialog.locator('[data-suppress-confirm]').click();
    expect(sent[0]).toEqual({path: 'suppress', body: {interface: 'HmIP-RF', address: '00010000000D01', channel: '0', key: 'LOW_BAT', until_clear: false}});
    await expect(card.locator('[data-message="00010000000D01:0:LOW_BAT"]')).toHaveCount(0);
    await pill(card).click();
    const row = card.locator('[data-suppressed="00010000000D01:0:LOW_BAT"]');
    await expect(row).toHaveAttribute('data-mechanism', 'interface');
    await expect(row.locator('[data-suppressed-status]')).toHaveText('state unknown - the interface does not report it');
    await row.locator('[data-unsuppress]').click();
    await expect(card.locator('[data-message="00010000000D01:0:LOW_BAT"]')).toBeVisible();
});

test('all messages of a device: nothing visible is left of it, the card stays with the pill when nothing is visible at all', async ({page, baseURL}) => {
    const card = await open(page, baseURL!);
    const sent = posts(page);
    await card.locator('[data-all]').click();
    await card.locator('[data-suppress="JEQ9000003:0:LOWBAT"]').click();
    let dialog = page.getByRole('dialog');
    await dialog.locator('[data-suppress-scope="all"]').check();
    await dialog.locator('[data-suppress-confirm]').click();
    expect(sent[0]).toEqual({path: 'suppress', body: {interface: 'BidCos-RF', address: 'JEQ9000003', key: '*', until_clear: false}});
    await expect(card.locator('[data-device="BidCos-RF:JEQ9000003"]')).toHaveCount(0);
    await expect(count(page)).toHaveAttribute('data-count', '1');
    await expect(pill(card)).toHaveText('Suppressed · 1');
    // the other device as a whole too, until its messages are gone: one rule per active message
    await card.locator('[data-suppress="00010000000D01:0:UNREACH"]').click();
    dialog = page.getByRole('dialog');
    await dialog.locator('[data-suppress-scope="all"]').check();
    await dialog.locator('[data-suppress-duration="until"]').check();
    await expect(dialog).toContainText('Until the messages that are active now are gone by themselves');
    await dialog.locator('[data-suppress-confirm]').click();
    expect(sent[1]).toEqual({path: 'suppress', body: {interface: 'HmIP-RF', address: '00010000000D01', key: '*', until_clear: true}});
    // nothing visible, something suppressed: what was suppressed stays findable
    await expect(count(page)).toHaveAttribute('data-count', '0');
    await expect(card).toHaveAttribute('data-service-messages', '0');
    await expect(card.locator('[data-service-messages-visible="none"]')).toHaveText('No service messages.');
    await expect(card.locator('[data-all]')).toHaveCount(0);
    await expect(pill(card)).toHaveText('Suppressed · 3');
    await pill(card).click();
    const whole = card.locator('[data-suppressed="JEQ9000003::*"]');
    await expect(whole.locator('.sm-text')).toHaveText('All messages of this device');
    await whole.locator('[data-unsuppress]').click();
    expect(sent[2]).toEqual({path: 'unsuppress', body: {interface: 'BidCos-RF', address: 'JEQ9000003', key: '*'}});
    await expect(count(page)).toHaveAttribute('data-count', '1');
    await expect(pill(card)).toHaveText('Suppressed · 2');
});

test('what was suppressed elsewhere is listed and can be lifted: an HmIP one, an inactive rule, a device that is gone', async ({page, baseURL}) => {
    const card = await open(page, baseURL!, {}, true);
    await expect(pill(card)).toHaveText('Suppressed · 3');
    await expect(pill(card)).toHaveAttribute('aria-label', '3 suppressed');
    // the pill keeps its box when it turns on, and the row beside it does not move
    const boxes = async () => ({pill: await pill(card).boundingBox(), all: await card.locator('[data-all]').boundingBox()});
    const before = await boxes();
    await pill(card).click();
    await expect(pill(card)).toHaveAttribute('aria-pressed', 'true');
    const after = await boxes();
    sameBox(after.pill, before.pill);
    sameBox(after.all, before.all);
    await expect(card.locator('[data-suppressed="00010000000D01:0:CONFIG_PENDING"] [data-suppressed-status]')).toHaveText('state unknown - the interface does not report it');
    await expect(card.locator('[data-suppressed="JEQ9000003:0:CONFIG_PENDING"] [data-suppressed-status]')).toHaveText('not active now');
    const gone = card.locator('[data-suppressed="JEQ9000009::*"]');
    await expect(gone.locator('[data-suppressed-status]')).toHaveText('device not present');
    await expect(card.locator('[data-suppressed-device="BidCos-RF:JEQ9000009"] .sm-device')).toHaveText('Alter Fensterkontakt');
    // the button keeps its box while the call is on its way
    const button = gone.locator('[data-unsuppress]');
    await button.scrollIntoViewIfNeeded();
    const box = await button.boundingBox();
    await page.route('**/service-messages/unsuppress', async (route) => {
        await new Promise((r) => setTimeout(r, 300));
        await route.continue();
    });
    await button.click();
    await expect(button).toBeDisabled();
    sameBox(await button.boundingBox(), box);
    await expect(gone).toHaveCount(0);
    await expect(pill(card)).toHaveText('Suppressed · 2');
    await page.unrouteAll({behavior: 'wait'});
    await card.locator('[data-suppressed="00010000000D01:0:CONFIG_PENDING"] [data-unsuppress]').click();
    await expect(pill(card)).toHaveText('Suppressed · 1');
});

test('a refusal stays in the dialog, and a failed lift beside its button', async ({page, baseURL}) => {
    const card = await open(page, baseURL!, {'stub-suppress-fail': '1'}, true);
    await card.locator('[data-all]').click();
    await card.locator('[data-suppress="JEQ9000003:0:LOWBAT"]').click();
    const dialog = page.getByRole('dialog');
    await dialog.locator('[data-suppress-confirm]').click();
    await expect(dialog.locator('[data-suppress-error]')).toContainText('Not suppressed: BidCos-RF answered fault -1: Failure');
    await expect(dialog.locator('[data-suppress-confirm]')).toBeEnabled();
    await dialog.locator('[data-suppress-cancel]').click();
    await pill(card).click();
    const row = card.locator('[data-suppressed="JEQ9000003:0:CONFIG_PENDING"]');
    await row.locator('[data-unsuppress]').click();
    await expect(row.locator('[data-unsuppress-error]')).toContainText('Not unsuppressed');
    await expect(row.locator('[data-unsuppress]')).toBeEnabled();
});

test('below configure nothing can be suppressed or lifted; the suppressed ones are still shown', async ({page, baseURL}) => {
    const card = await open(page, baseURL!, {'stub-level': 'operate'}, true);
    await card.locator('[data-all]').click();
    await expect(card.locator('[data-message="JEQ9000003:0:LOWBAT"]')).toBeVisible();
    await expect(card.locator('[data-suppress]')).toHaveCount(0);
    await pill(card).click();
    await expect(card.locator('[data-suppressed]')).toHaveCount(3);
    await expect(card.locator('[data-unsuppress]')).toHaveCount(0);
});

test('configure may suppress', async ({page, baseURL}) => {
    const card = await open(page, baseURL!, {'stub-level': 'configure'});
    await card.locator('[data-all]').click();
    await expect(card.locator('[data-suppress="JEQ9000003:0:LOWBAT"]')).toBeVisible();
});

test('in German', async ({page, baseURL}) => {
    await page.addInitScript(() => localStorage.setItem('ol.language', 'de'));
    const card = await open(page, baseURL!, {}, true);
    await expect(pill(card)).toHaveText('Unterdrückt · 3');
    await expect(pill(card)).toHaveAttribute('aria-label', '3 Meldungen unterdrückt');
    await card.locator('[data-all]').click();
    const suppress = card.locator('[data-suppress="JEQ9000003:0:LOWBAT"]');
    await expect(suppress).toHaveAttribute('title', 'Meldung unterdrücken');
    await suppress.click();
    const dialog = page.getByRole('dialog');
    await expect(dialog).toContainText('Meldung unterdrücken');
    await expect(dialog).toContainText('Nur diese Meldung');
    await expect(dialog).toContainText('Alle Meldungen dieses Geräts');
    await expect(dialog).toContainText('Dauerhaft, bis Sie die Unterdrückung aufheben');
    await expect(dialog).toContainText('Bis die Meldung von selbst verschwindet');
    await expect(dialog.locator('[data-suppress-effect] p:not(.sm-ask-hidden)')).toContainText('Das System meldet den Zustand dann keiner Anwendung mehr');
    await expect(dialog.locator('[data-suppress-confirm]')).toHaveText('Unterdrücken');
    await dialog.locator('[data-suppress-cancel]').click();
    await pill(card).click();
    await expect(card.locator('[data-unsuppress]').first()).toHaveText('Unterdrückung aufheben');
    await expect(card.locator('[data-suppressed="JEQ9000009::*"] [data-suppressed-status]')).toHaveText('Gerät nicht vorhanden');
    await expect(card.locator('[data-suppressed="JEQ9000003:0:CONFIG_PENDING"] [data-suppressed-status]')).toHaveText('zurzeit nicht aktiv');
    await expect(card.locator('[data-suppressed="00010000000D01:0:CONFIG_PENDING"] [data-suppressed-status]')).toHaveText('Zustand unbekannt - die Schnittstelle meldet ihn nicht');
});
