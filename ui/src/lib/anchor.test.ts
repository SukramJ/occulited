import {afterEach, describe, expect, it, vi} from 'vitest';
import {anchoredAt, scrollToAnchor} from './anchor';

// task 132: a section scrolls itself into view when the URL's anchor names it
describe('anchoredAt', () => {
    it.each([
        ['https', '#https', true],
        ['https', '', false],
        ['https', '#https-x', false],
        ['api-tokens', '#api-tokens', true],
        ['https', 'https', false],
    ])('%s at %j is %s', (id, hash, want) => {
        expect(anchoredAt(id, hash)).toBe(want);
    });
});

// occulited B-159: the second jump (400 ms later, for a section pushed down by one above it that is still loading) left
// a reader who had scrolled in between no say - it pulled the page back to the anchor under him; on a loaded runner the
// Users page's #api-tokens did it to topbar-sticky.spec's scroll to the top
describe('scrollToAnchor', () => {
    afterEach(() => {
        vi.useRealTimers();
        vi.unstubAllGlobals();
    });
    function page(hash: string) {
        vi.useFakeTimers();
        const listeners = new Map<string, Set<() => void>>();
        const jumps: string[] = [];
        vi.stubGlobal('location', {hash});
        vi.stubGlobal('window', {
            addEventListener: (e: string, f: () => void) => listeners.set(e, (listeners.get(e) ?? new Set()).add(f)),
            removeEventListener: (e: string, f: () => void) => listeners.get(e)?.delete(f),
        });
        vi.stubGlobal('document', {getElementById: (id: string) => ({scrollIntoView: () => jumps.push(id)})});
        const fire = (e: string) => listeners.get(e)?.forEach((f) => f());
        const listening = () => [...listeners.values()].reduce((n, s) => n + s.size, 0);
        return {jumps, fire, listening};
    }
    it('jumps at once and once more 400 ms later, then stops listening', () => {
        const p = page('#api-tokens');
        scrollToAnchor('api-tokens');
        vi.advanceTimersByTime(0);
        expect(p.jumps).toEqual(['api-tokens']);
        vi.advanceTimersByTime(400);
        expect(p.jumps).toEqual(['api-tokens', 'api-tokens']);
        expect(p.listening()).toBe(0);
    });
    it.each(['wheel', 'touchstart', 'keydown'])('a %s in between keeps the reader where he scrolled to', (e) => {
        const p = page('#api-tokens');
        scrollToAnchor('api-tokens');
        vi.advanceTimersByTime(0);
        p.fire(e);
        vi.advanceTimersByTime(400);
        expect(p.jumps).toEqual(['api-tokens']);
        expect(p.listening()).toBe(0);
    });
    it('a wheel before the first jump: no jump at all', () => {
        const p = page('#api-tokens');
        scrollToAnchor('api-tokens');
        p.fire('wheel');
        vi.advanceTimersByTime(500);
        expect(p.jumps).toEqual([]);
    });
    it('another anchor: nothing, and no listener', () => {
        const p = page('#https');
        scrollToAnchor('api-tokens');
        vi.advanceTimersByTime(500);
        expect(p.jumps).toEqual([]);
        expect(p.listening()).toBe(0);
    });
});
