// occulited task 216: an upload whose bytes can be watched. fetch() reports no upload progress, so a
// file goes over XMLHttpRequest here (upload.onprogress) and the answer comes back as a Response, so
// a page reads it as it read fetch's: res.ok, res.status, res.json(), res.text(). The headers are the
// caller's (REQUEST_HEADER, credentialHeaders()); an AbortSignal cancels it as it cancels a fetch.

/** what the bar shows: the bytes sent of the total, the rate, and whether the bytes are all out and
 *  the server is checking the file (the answer not there yet) */
export interface UploadState {
    phase: 'sending' | 'checking';
    loaded: number;
    total: number;
    /** bytes per second over the last few seconds; 0 until there are two samples */
    rate: number;
}

const WINDOW_MS = 3000;

/** The rate over the last WINDOW_MS of samples: [time in ms, bytes sent]. */
export class UploadMeter {
    private samples: [number, number][] = [];
    constructor(public total: number) {}
    /** a progress event: the state the bar shows */
    sample(now: number, loaded: number, total = this.total): UploadState {
        if (total > 0) this.total = total;
        this.samples.push([now, loaded]);
        while (this.samples.length > 2 && now - this.samples[1]![0] >= WINDOW_MS) this.samples.shift();
        const [t0, b0] = this.samples[0]!;
        const rate = now > t0 && loaded >= b0 ? ((loaded - b0) * 1000) / (now - t0) : 0;
        return {phase: 'sending', loaded, total: this.total, rate};
    }
}

/** the percent sent, 0..100, or null without a total */
export function uploadPercent(s: UploadState): number | null {
    return s.total > 0 ? Math.min(100, Math.floor((s.loaded * 100) / s.total)) : null;
}

/** the seconds left at the current rate, or null when it cannot be said */
export function secondsLeft(s: UploadState): number | null {
    if (s.total <= 0 || s.rate <= 0) return null;
    return Math.max(0, Math.ceil((s.total - s.loaded) / s.rate));
}

/** 1.5 MB, 120 MB: one decimal below 100 MB */
export const mbNum = (n: number) => (n / 1048576).toFixed(n >= 100 * 1048576 ? 0 : 1);
export const rateText = (n: number) => (n >= 1048576 ? `${(n / 1048576).toFixed(1)} MB/s` : `${Math.round(n / 1024)} KB/s`);

// the statuses a Response cannot carry a body with
const NULL_BODY = new Set([101, 103, 204, 205, 304]);

function responseHeaders(raw: string): Headers {
    const h = new Headers();
    for (const line of raw.trim().split(/[\r\n]+/)) {
        const i = line.indexOf(':');
        if (i <= 0) continue;
        try {
            h.append(line.slice(0, i).trim(), line.slice(i + 1).trim());
        } catch {
            /* a header the Headers class refuses */
        }
    }
    return h;
}

export interface UploadOptions {
    method?: string;
    headers?: Record<string, string>;
    /** every progress event, and once more with phase 'checking' when the last byte is out */
    onProgress?: (s: UploadState) => void;
    signal?: AbortSignal;
}

/** POST (or PUT) a body with upload progress; resolves with the answer as a Response, rejects as fetch
 *  does: a TypeError when the network failed, an AbortError when the signal cancelled it */
export function upload(path: string, body: FormData | Blob, opts: UploadOptions = {}): Promise<Response> {
    return new Promise((resolve, reject) => {
        const xhr = new XMLHttpRequest();
        const size = body instanceof Blob ? body.size : 0;
        const meter = new UploadMeter(size);
        let last: UploadState = {phase: 'sending', loaded: 0, total: size, rate: 0};
        const report = (s: UploadState) => {
            last = s;
            opts.onProgress?.(s);
        };
        xhr.open(opts.method ?? 'POST', path);
        for (const [k, v] of Object.entries(opts.headers ?? {})) xhr.setRequestHeader(k, v);
        xhr.upload.onprogress = (e) => report(meter.sample(performance.now(), e.loaded, e.lengthComputable ? e.total : 0));
        // every byte is out: what follows is the server's check, a phase of its own
        xhr.upload.onload = () => report({...last, phase: 'checking', loaded: Math.max(last.loaded, last.total), rate: 0});
        xhr.onload = () => {
            const status = xhr.status;
            if (status < 200 || status > 599) {
                reject(new TypeError(`upload failed (${status})`));
                return;
            }
            resolve(new Response(NULL_BODY.has(status) ? null : xhr.responseText, {status, statusText: xhr.statusText, headers: responseHeaders(xhr.getAllResponseHeaders())}));
        };
        xhr.onerror = () => reject(new TypeError('Failed to fetch'));
        xhr.ontimeout = () => reject(new TypeError('Failed to fetch'));
        xhr.onabort = () => reject(new DOMException('The upload was cancelled.', 'AbortError'));
        if (opts.signal) {
            if (opts.signal.aborted) {
                reject(new DOMException('The upload was cancelled.', 'AbortError'));
                return;
            }
            opts.signal.addEventListener('abort', () => xhr.abort(), {once: true});
        }
        report(last);
        xhr.send(body);
    });
}
