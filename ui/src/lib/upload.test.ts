import {afterEach, describe, expect, it} from 'vitest';
import {secondsLeft, upload, uploadPercent, UploadMeter, type UploadState} from './upload';

// occulited task 216: the figures the bar shows
describe('UploadMeter', () => {
    it('measures the rate over the last seconds, not since the start', () => {
        const m = new UploadMeter(100 * 1048576);
        m.sample(0, 0);
        m.sample(1000, 10 * 1048576);
        expect(m.sample(2000, 20 * 1048576).rate).toBe(10 * 1048576);
        // the link slows down: four seconds later the window holds only the slow part
        m.sample(4000, 21 * 1048576);
        m.sample(5000, 21.5 * 1048576);
        const s = m.sample(6000, 22 * 1048576);
        expect(s.rate).toBeLessThan(2 * 1048576);
        expect(s.total).toBe(100 * 1048576);
    });
    it('takes the total from the event when it knows none', () => {
        const m = new UploadMeter(0);
        expect(m.sample(0, 0, 2048).total).toBe(2048);
        expect(m.sample(10, 1024).total).toBe(2048);
    });
    it('says no rate from one sample', () => {
        expect(new UploadMeter(10).sample(0, 5).rate).toBe(0);
    });
});

describe('uploadPercent and secondsLeft', () => {
    const s = (loaded: number, total: number, rate: number): UploadState => ({phase: 'sending', loaded, total, rate});
    it('rounds the percent down and caps it', () => {
        expect(uploadPercent(s(999, 1000, 0))).toBe(99);
        expect(uploadPercent(s(1200, 1000, 0))).toBe(100);
        expect(uploadPercent(s(10, 0, 0))).toBe(null);
    });
    it('says the time left at the rate, nothing without one', () => {
        expect(secondsLeft(s(50, 100, 10))).toBe(5);
        expect(secondsLeft(s(50, 100, 0))).toBe(null);
        expect(secondsLeft(s(50, 0, 10))).toBe(null);
    });
});

// a stand-in for the browser's XMLHttpRequest: the test drives its events
class FakeXHR {
    static last: FakeXHR;
    method = '';
    url = '';
    headers: Record<string, string> = {};
    status = 0;
    statusText = '';
    responseText = '';
    sent: unknown;
    aborted = false;
    upload: {onprogress?: (e: {loaded: number; total: number; lengthComputable: boolean}) => void; onload?: () => void} = {};
    onload?: () => void;
    onerror?: () => void;
    ontimeout?: () => void;
    onabort?: () => void;
    constructor() {
        FakeXHR.last = this;
    }
    open(method: string, url: string) {
        this.method = method;
        this.url = url;
    }
    setRequestHeader(k: string, v: string) {
        this.headers[k] = v;
    }
    getAllResponseHeaders() {
        return 'content-type: application/json\r\nx-test: 1\r\n';
    }
    send(body: unknown) {
        this.sent = body;
    }
    abort() {
        this.aborted = true;
        this.onabort?.();
    }
    answer(status: number, text: string) {
        this.status = status;
        this.statusText = status === 200 ? 'OK' : 'Unprocessable';
        this.responseText = text;
        this.onload?.();
    }
}
const realXHR = (globalThis as {XMLHttpRequest?: unknown}).XMLHttpRequest;
afterEach(() => {
    (globalThis as {XMLHttpRequest?: unknown}).XMLHttpRequest = realXHR;
});

describe('upload', () => {
    it('sends with the headers, reports the bytes, then the check, and answers as a Response', async () => {
        (globalThis as {XMLHttpRequest?: unknown}).XMLHttpRequest = FakeXHR;
        const seen: UploadState[] = [];
        const body = new Blob([new Uint8Array(1000)]);
        const p = upload('/api/x/upload', body, {headers: {'X-Occulite-Request': '1'}, onProgress: (s) => seen.push(s)});
        const x = FakeXHR.last;
        expect([x.method, x.url, x.headers['X-Occulite-Request'], x.sent]).toEqual(['POST', '/api/x/upload', '1', body]);
        x.upload.onprogress?.({loaded: 400, total: 1000, lengthComputable: true});
        x.upload.onprogress?.({loaded: 1000, total: 1000, lengthComputable: true});
        x.upload.onload?.();
        x.answer(200, '{"ok":true}');
        const res = await p;
        expect(res.ok).toBe(true);
        expect(res.headers.get('x-test')).toBe('1');
        expect(await res.json()).toEqual({ok: true});
        expect(seen.map((s) => [s.phase, s.loaded])).toEqual([['sending', 0], ['sending', 400], ['sending', 1000], ['checking', 1000]]);
    });
    it('hands a refusal on as the Response it is', async () => {
        (globalThis as {XMLHttpRequest?: unknown}).XMLHttpRequest = FakeXHR;
        const p = upload('/api/x', new Blob(['a']), {method: 'PUT'});
        expect(FakeXHR.last.method).toBe('PUT');
        FakeXHR.last.answer(422, '{"error":"bad"}');
        const res = await p;
        expect([res.ok, res.status]).toEqual([false, 422]);
        expect(await res.json()).toEqual({error: 'bad'});
    });
    it('a 204 has no body', async () => {
        (globalThis as {XMLHttpRequest?: unknown}).XMLHttpRequest = FakeXHR;
        const p = upload('/api/x', new Blob(['a']));
        FakeXHR.last.answer(204, '');
        expect((await p).status).toBe(204);
    });
    it('fails as fetch fails: a TypeError for the network, an AbortError for the signal', async () => {
        (globalThis as {XMLHttpRequest?: unknown}).XMLHttpRequest = FakeXHR;
        const p = upload('/api/x', new Blob(['a']));
        FakeXHR.last.onerror?.();
        await expect(p).rejects.toBeInstanceOf(TypeError);
        const ac = new AbortController();
        const q = upload('/api/x', new Blob(['a']), {signal: ac.signal});
        ac.abort();
        expect(FakeXHR.last.aborted).toBe(true);
        await expect(q).rejects.toMatchObject({name: 'AbortError'});
    });
});
