// occulited B-203 (the maintainer, 2026-12-01): a tile ignores a device report that predates the latest action. A
// device answers each write with its own report, and that report can arrive after the next click: a Stop clicked on a
// blind before its "moving up" came, a thermostat's + clicked again before the first setpoint came back, a dimmer set
// twice. The late report then showed for a moment ("Moving up · 100 %", 21.0 °C between 21.5 and 21.5) before the
// latest action's own report. B-108's rules stay: an action shows at once, a held report shows once the device stands,
// and a device that does not answer is shown as it last reported once the wait is over.
//
// Two rules, per channel:
// - a written value (a setpoint, a level, a switch state) not yet reported back is superseded by the next write of the
//   same datapoint: a report of the superseded value is the late answer to the earlier write and is held;
// - a blind's or a lock's pending action (B-108) superseded by STOP or by another action before the device reported it:
//   the device's report of that action is held - its motion (or, after STOP, any motion) and the echo of its target -
//   until the device reports the latest one: standing after STOP, moving the new way after another action.
// What is held is dropped once the latest write or action is reported, and shown as the device's last report when it
// is not reported within SUPERSEDED_MS.

import {motion, type Description, type Model, type Values} from './channels';

/** How long the late reports of a superseded write or action are held for (ms). */
export const SUPERSEDED_MS = 10_000;

const MOTION_KEYS = ['PROCESS', 'WORKING', 'ACTIVITY_STATE', 'DIRECTION'];

/** Whether two datapoint values are the same: numbers within a millionth (a FLOAT comes back as 21 or 21.000001),
 *  a boolean and its number alike (BidCos says 1 for true now and then). */
export function sameValue(a: unknown, b: unknown): boolean {
    if (a === b) return true;
    const n = (v: unknown) => (typeof v === 'number' ? v : typeof v === 'boolean' ? Number(v) : typeof v === 'string' && v.trim() !== '' ? Number(v) : NaN);
    const x = n(a);
    const y = n(b);
    return Number.isFinite(x) && Number.isFinite(y) && Math.abs(x - y) < 1e-6;
}

type Held = {value: unknown; at?: string};

type Track = {
    /** the latest written value per datapoint, not yet reported back (each until its own time) */
    sent: Map<string, {value: unknown; until: number}>;
    /** the superseded written values per datapoint whose late report is held */
    stale: Map<string, unknown[]>;
    /** a superseded pending action: the latest action, whose report ends the hold - 'stop', or the new direction */
    after?: 'stop' | 'up' | 'down';
    /** the reports held, per datapoint the newest */
    held: Map<string, Held>;
    /** when the stale values and the action's hold end */
    until: number;
};

/** What a report does: held (ignored for now), or shown - with the held motion that the latest action's report
 *  completes (a held ACTIVITY_STATE DOWN, say, before the PROCESS that says the blind moves). */
export type Verdict = {hold: true} | {hold: false; apply?: Record<string, Held>};

/** The datapoints that decide whether a channel moves: PROCESS or WORKING where it has them, else its direction. */
function decisive(key: string, values: Values, desc?: Description): boolean {
    const has = (k: string) => (!!desc && k in desc) || values[k] !== undefined;
    return has('PROCESS') || has('WORKING') ? key === 'PROCESS' || key === 'WORKING' : key === 'ACTIVITY_STATE' || key === 'DIRECTION';
}

export class Superseded {
    private tracks = new Map<string, Track>();

    private track(ref: string): Track {
        let t = this.tracks.get(ref);
        if (!t) {
            t = {sent: new Map(), stale: new Map(), held: new Map(), until: 0};
            this.tracks.set(ref, t);
        }
        return t;
    }

    private tidy(ref: string, now: number) {
        const t = this.tracks.get(ref);
        if (!t) return;
        for (const [k, s] of t.sent) if (now >= s.until) t.sent.delete(k);
        if (now >= t.until) {
            t.stale.clear();
            t.after = undefined;
        }
        if (!t.sent.size && !t.stale.size && !t.after && !t.held.size) this.tracks.delete(ref);
    }

    /** A value is written that the channel reports back (not an action of B-108's). An earlier write of the datapoint
     *  that has not come back yet is superseded. */
    wrote(ref: string, key: string, value: unknown, now: number) {
        this.tidy(ref, now);
        const t = this.track(ref);
        const prev = t.sent.get(key);
        const stale = (t.stale.get(key) ?? []).filter((v) => !sameValue(v, value));
        if (prev && !sameValue(prev.value, value)) {
            stale.push(prev.value);
            t.until = now + SUPERSEDED_MS;
        }
        if (stale.length) t.stale.set(key, stale);
        else t.stale.delete(key);
        t.sent.set(key, {value, until: now + SUPERSEDED_MS});
    }

    /** The write was refused: nothing comes back for it. */
    failed(ref: string, key: string, now: number) {
        this.tracks.get(ref)?.sent.delete(key);
        this.tidy(ref, now);
    }

    /** A pending action (its write prev) is superseded by STOP or by another action (its direction) before the device
     *  reported it. An action without a direction cannot be told from the old one's: only the old target is held. */
    superseded(ref: string, prev: {key: string; value: unknown}, next: 'stop' | 'up' | 'down' | undefined, now: number) {
        this.tidy(ref, now);
        const t = this.track(ref);
        t.stale.set(prev.key, [...(t.stale.get(prev.key) ?? []), prev.value]);
        t.after = next;
        t.until = now + SUPERSEDED_MS;
    }

    /** Whether a value of a datapoint is the late report of a superseded write. */
    isStale(ref: string, key: string, value: unknown, now: number): boolean {
        const t = this.tracks.get(ref);
        return !!t && now < t.until && !!t.stale.get(key)?.some((v) => sameValue(v, value));
    }

    /** When the hold of the channel ends, or undefined when nothing is held or watched. */
    until(ref: string): number | undefined {
        const t = this.tracks.get(ref);
        return t && (t.stale.size || t.after || t.held.size) ? t.until : undefined;
    }

    /** The device reports key=value on the channel (values: what the channel shows now, without it). */
    report(ref: string, key: string, value: unknown, at: string | undefined, now: number, ch: {model: Model; values: Values; desc?: Description}): Verdict {
        const t = this.tracks.get(ref);
        if (!t) return {hold: false};
        // the wait is over (the timer is late): what was held is the device's last word, before this report
        let late: Record<string, Held> | undefined;
        if (now >= t.until && t.held.size) {
            late = Object.fromEntries(t.held);
            delete late[key];
            t.held.clear();
        }
        this.tidy(ref, now);
        const shown = (apply?: Record<string, Held>): Verdict => (late || apply ? {hold: false, apply: {...late, ...apply}} : {hold: false});
        // the latest write came back: the earlier ones' late reports are over
        const sent = t.sent.get(key);
        if (sent && sameValue(sent.value, value)) {
            t.sent.delete(key);
            t.stale.delete(key);
            t.held.delete(key);
            this.tidy(ref, now);
            return shown();
        }
        if (this.isStale(ref, key, value, now)) {
            t.held.set(key, {value, at});
            return {hold: true};
        }
        if (t.after && MOTION_KEYS.includes(key)) {
            const motionHeld = Object.fromEntries([...t.held].filter(([k]) => MOTION_KEYS.includes(k)));
            const v: Values = {...ch.values, ...Object.fromEntries(Object.entries(motionHeld).map(([k, h]) => [k, h.value])), [key]: value};
            const m = motion(ch.model, v, ch.desc);
            const reported = t.after === 'stop' ? !m && decisive(key, ch.values, ch.desc) : m?.dir === t.after;
            if (!reported) {
                t.held.set(key, {value, at});
                return {hold: true};
            }
            // the latest action's own report: the superseded action's reports are over. After another action the held
            // motion is the first half of its report (its direction before its PROCESS); after STOP it is the old one's
            const stop = t.after === 'stop';
            t.after = undefined;
            t.stale.clear();
            t.held.clear();
            this.tidy(ref, now);
            delete motionHeld[key];
            return shown(stop ? undefined : motionHeld);
        }
        t.held.delete(key);
        this.tidy(ref, now);
        return shown();
    }

    /** The wait is over: the reports held, to be shown as the device's last word. */
    expire(ref: string, now: number): Record<string, Held> {
        const t = this.tracks.get(ref);
        if (!t || now < t.until) return {};
        const held = Object.fromEntries(t.held);
        t.held.clear();
        this.tidy(ref, now);
        return held;
    }
}
