import {describe, expect, it} from 'vitest';
import {classify, type Description, type Model, type Values} from './channels';
import {sameValue, Superseded, SUPERSEDED_MS} from './superseded';

// occulited B-203: a tile ignores a device report that predates the latest action

const hmipBlind: Description = {
    LEVEL: {TYPE: 'FLOAT', OPERATIONS: 7, MIN: 0, MAX: 1},
    STOP: {TYPE: 'ACTION', OPERATIONS: 2},
    ACTIVITY_STATE: {TYPE: 'ENUM', OPERATIONS: 5, VALUE_LIST: ['UNKNOWN', 'UP', 'DOWN', 'STABLE']},
    PROCESS: {TYPE: 'ENUM', OPERATIONS: 5, VALUE_LIST: ['STABLE', 'NOT_STABLE']},
};
const bidcosBlind: Description = {
    LEVEL: {TYPE: 'FLOAT', OPERATIONS: 7, MIN: 0, MAX: 1},
    STOP: {TYPE: 'ACTION', OPERATIONS: 2},
    DIRECTION: {TYPE: 'ENUM', OPERATIONS: 5, VALUE_LIST: ['NONE', 'UP', 'DOWN', 'UNDEFINED']},
    WORKING: {TYPE: 'BOOL', OPERATIONS: 5},
};
const blind: Model = {widget: 'blind', tile: 'act-open', stateKey: 'LEVEL', commandKey: 'STOP'};
const thermo: Model = {widget: 'thermostat', tile: 'act-open', stateKey: 'SET_POINT_TEMPERATURE', commandKey: 'SET_POINT_TEMPERATURE'};

/** a channel that takes the reports the tracker lets through, as AppPage does */
function channel(model: Model, values: Values, desc?: Description) {
    const s = new Superseded();
    const ch = {model, values: {...values}, desc};
    const shown: string[] = [];
    const report = (key: string, value: unknown, now: number) => {
        const v = s.report('r', key, value, undefined, now, ch);
        if (v.hold) {
            shown.push(`held ${key}`);
            return;
        }
        for (const [k, h] of Object.entries(v.apply ?? {})) ch.values[k] = h.value;
        ch.values[key] = value;
        shown.push(`${key}=${String(value)}`);
    };
    return {s, ch, shown, report};
}

describe('sameValue', () => {
    it('takes a FLOAT within a millionth, a boolean as its number, never an empty string as 0', () => {
        expect(sameValue(21, 21.0000001)).toBe(true);
        expect(sameValue(21, 21.5)).toBe(false);
        expect(sameValue(true, 1)).toBe(true);
        expect(sameValue(false, 0)).toBe(true);
        expect(sameValue('1', 1)).toBe(true);
        expect(sameValue('', 0)).toBe(false);
        expect(sameValue(null, 0)).toBe(false);
        expect(sameValue(undefined, undefined)).toBe(true);
        expect(sameValue('UP', 'UP')).toBe(true);
        expect(sameValue('UP', 'DOWN')).toBe(false);
    });
});

describe('a written value superseded before it came back', () => {
    it('holds the late report of the earlier write and shows the latest one', () => {
        const {s, report, shown, ch} = channel(thermo, {SET_POINT_TEMPERATURE: 21.5});
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22, 0);
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22.5, 100);
        report('SET_POINT_TEMPERATURE', 22, 600);
        report('SET_POINT_TEMPERATURE', 22.5, 700);
        expect(shown).toEqual(['held SET_POINT_TEMPERATURE', 'SET_POINT_TEMPERATURE=22.5']);
        expect(ch.values.SET_POINT_TEMPERATURE).toBe(22.5);
        // over: nothing is watched any more, a later report of 22 is the device's
        expect(s.until('r')).toBeUndefined();
        report('SET_POINT_TEMPERATURE', 22, 800);
        expect(ch.values.SET_POINT_TEMPERATURE).toBe(22);
    });

    it('holds nothing when the earlier write came back before the next one', () => {
        const {s, report, shown} = channel(thermo, {SET_POINT_TEMPERATURE: 21.5});
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22, 0);
        report('SET_POINT_TEMPERATURE', 22, 300);
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22.5, 400);
        report('SET_POINT_TEMPERATURE', 22, 500);
        expect(shown).toEqual(['SET_POINT_TEMPERATURE=22', 'SET_POINT_TEMPERATURE=22']);
        expect(s.until('r')).toBeUndefined();
    });

    it('shows a report of another value (the device or someone at it), and keeps holding the stale one', () => {
        const {s, report, shown} = channel(thermo, {SET_POINT_TEMPERATURE: 21.5});
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22, 0);
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22.5, 100);
        report('SET_POINT_TEMPERATURE', 19, 200);
        report('SET_POINT_TEMPERATURE', 22, 300);
        expect(shown).toEqual(['SET_POINT_TEMPERATURE=19', 'held SET_POINT_TEMPERATURE']);
    });

    it('a switch on, off, on: both late reports of the earlier writes are held', () => {
        const sw: Model = {widget: 'switch', tile: 'act', stateKey: 'STATE', commandKey: 'STATE'};
        const {s, report, shown, ch} = channel(sw, {STATE: false});
        s.wrote('r', 'STATE', true, 0);
        s.wrote('r', 'STATE', false, 50);
        report('STATE', true, 300);
        expect(ch.values.STATE).toBe(false);
        report('STATE', false, 400);
        expect(shown).toEqual(['held STATE', 'STATE=false']);
    });

    it('a write again of a value that was superseded is the latest, not stale', () => {
        const {s} = channel(thermo, {SET_POINT_TEMPERATURE: 21.5});
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22, 0);
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22.5, 100);
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22, 200);
        expect(s.isStale('r', 'SET_POINT_TEMPERATURE', 22, 300)).toBe(false);
        expect(s.isStale('r', 'SET_POINT_TEMPERATURE', 22.5, 300)).toBe(true);
    });

    it('a refused write is not waited for: the next write supersedes nothing', () => {
        const {s} = channel(thermo, {SET_POINT_TEMPERATURE: 21.5});
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22, 0);
        s.failed('r', 'SET_POINT_TEMPERATURE', 10);
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22.5, 100);
        expect(s.isStale('r', 'SET_POINT_TEMPERATURE', 22, 200)).toBe(false);
    });

    it('an earlier write older than the wait supersedes nothing', () => {
        const {s} = channel(thermo, {SET_POINT_TEMPERATURE: 21.5});
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22, 0);
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22.5, SUPERSEDED_MS + 1);
        expect(s.isStale('r', 'SET_POINT_TEMPERATURE', 22, SUPERSEDED_MS + 2)).toBe(false);
    });

    it('the latest write never comes back: after the wait the held report is the device\'s last word', () => {
        const {s, report, ch} = channel(thermo, {SET_POINT_TEMPERATURE: 21.5});
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22, 0);
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22.5, 100);
        report('SET_POINT_TEMPERATURE', 22, 300);
        expect(s.until('r')).toBe(100 + SUPERSEDED_MS);
        expect(s.expire('r', 5000)).toEqual({});
        expect(s.expire('r', 100 + SUPERSEDED_MS)).toEqual({SET_POINT_TEMPERATURE: {value: 22, at: undefined}});
        expect(s.until('r')).toBeUndefined();
        expect(ch.values.SET_POINT_TEMPERATURE).toBe(21.5);
    });

    it('a timer that comes late: the next report brings the held one with it', () => {
        const {s, report, ch} = channel(thermo, {SET_POINT_TEMPERATURE: 21.5, ACTUAL_TEMPERATURE: 20});
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22, 0);
        s.wrote('r', 'SET_POINT_TEMPERATURE', 22.5, 100);
        report('SET_POINT_TEMPERATURE', 22, 300);
        report('ACTUAL_TEMPERATURE', 20.5, 100 + SUPERSEDED_MS);
        expect(ch.values).toMatchObject({SET_POINT_TEMPERATURE: 22, ACTUAL_TEMPERATURE: 20.5});
    });
});

describe('a pending blind action superseded by STOP before the device reported it', () => {
    for (const [name, desc, start, moving, stand] of [
        ['HmIP', hmipBlind, {LEVEL: 0.3, ACTIVITY_STATE: 3, PROCESS: 0}, [['LEVEL', 1], ['ACTIVITY_STATE', 1], ['PROCESS', 1]], [['LEVEL', 0.3], ['PROCESS', 0], ['ACTIVITY_STATE', 3]]],
        ['BidCos', bidcosBlind, {LEVEL: 0.3, DIRECTION: 0, WORKING: false}, [['LEVEL', 1], ['DIRECTION', 1], ['WORKING', true]], [['LEVEL', 0.3], ['WORKING', false], ['DIRECTION', 0]]],
    ] as const) {
        it(`${name}: holds the late echo and motion, shows the stop's report`, () => {
            const {s, report, shown, ch} = channel(blind, start, desc);
            s.superseded('r', {key: 'LEVEL', value: 1}, 'stop', 0);
            for (const [k, v] of moving) report(k, v, 300);
            expect(shown).toEqual(moving.map(([k]) => `held ${k}`));
            expect(ch.values).toEqual(start);
            for (const [k, v] of stand) report(k, v, 400);
            expect(shown.slice(3)).toEqual(stand.map(([k, v]) => `${k}=${String(v)}`));
            expect(ch.values).toEqual(start);
            expect(s.until('r')).toBeUndefined();
        });
    }

    it('the direction before PROCESS in the stop\'s report does not count as standing', () => {
        const {s, report, shown} = channel(blind, {LEVEL: 0.3, ACTIVITY_STATE: 3, PROCESS: 0}, hmipBlind);
        s.superseded('r', {key: 'LEVEL', value: 1}, 'stop', 0);
        report('ACTIVITY_STATE', 1, 100);
        expect(shown).toEqual(['held ACTIVITY_STATE']);
        report('PROCESS', 1, 110);
        report('ACTIVITY_STATE', 3, 200);
        expect(shown.at(-1)).toBe('held ACTIVITY_STATE');
        report('PROCESS', 0, 210);
        expect(shown.at(-1)).toBe('PROCESS=0');
    });

    it('a channel with only a direction: its NONE is the stop\'s report', () => {
        const desc: Description = {LEVEL: hmipBlind.LEVEL!, DIRECTION: bidcosBlind.DIRECTION!};
        const {s, report, shown} = channel(blind, {LEVEL: 0.3, DIRECTION: 0}, desc);
        s.superseded('r', {key: 'LEVEL', value: 1}, 'stop', 0);
        report('DIRECTION', 1, 100);
        report('DIRECTION', 0, 200);
        expect(shown).toEqual(['held DIRECTION', 'DIRECTION=0']);
    });

    it('the device never reports standing (the Stop was lost): after the wait its motion shows', () => {
        const {s, report} = channel(blind, {LEVEL: 0.3, ACTIVITY_STATE: 3, PROCESS: 0}, hmipBlind);
        s.superseded('r', {key: 'LEVEL', value: 1}, 'stop', 0);
        report('ACTIVITY_STATE', 1, 300);
        report('PROCESS', 1, 300);
        expect(s.until('r')).toBe(SUPERSEDED_MS);
        expect(s.expire('r', SUPERSEDED_MS)).toEqual({ACTIVITY_STATE: {value: 1, at: undefined}, PROCESS: {value: 1, at: undefined}});
    });

    it('a level that is not the old target shows (where the blind stands)', () => {
        const {s, report, shown} = channel(blind, {LEVEL: 0.3, ACTIVITY_STATE: 3, PROCESS: 0}, hmipBlind);
        s.superseded('r', {key: 'LEVEL', value: 1}, 'stop', 0);
        report('LEVEL', 0.35, 100);
        expect(shown).toEqual(['LEVEL=0.35']);
        expect(s.isStale('r', 'LEVEL', 1, 100)).toBe(true);
        expect(s.isStale('r', 'LEVEL', 0.35, 100)).toBe(false);
    });
});

describe('a pending action superseded by another one', () => {
    it('a blind: Up superseded by Down - the late motion up is held, the down report shows with its direction', () => {
        const {s, report, shown, ch} = channel(blind, {LEVEL: 0.3, ACTIVITY_STATE: 3, PROCESS: 0}, hmipBlind);
        s.superseded('r', {key: 'LEVEL', value: 1}, 'down', 0);
        report('LEVEL', 1, 300);
        report('ACTIVITY_STATE', 1, 300);
        report('PROCESS', 1, 300);
        expect(shown).toEqual(['held LEVEL', 'held ACTIVITY_STATE', 'held PROCESS']);
        // the down report: its direction first - with the held PROCESS 1 that is the motion down
        report('ACTIVITY_STATE', 2, 400);
        expect(shown.at(-1)).toBe('ACTIVITY_STATE=2');
        expect(ch.values).toMatchObject({ACTIVITY_STATE: 2, PROCESS: 1, LEVEL: 0.3});
        expect(s.until('r')).toBeUndefined();
    });

    it('a blind: the new direction comes without PROCESS yet - held until PROCESS says it moves', () => {
        const {s, report, shown, ch} = channel(blind, {LEVEL: 0.3, ACTIVITY_STATE: 3, PROCESS: 0}, hmipBlind);
        s.superseded('r', {key: 'LEVEL', value: 1}, 'down', 0);
        report('ACTIVITY_STATE', 2, 400);
        report('PROCESS', 1, 400);
        expect(shown).toEqual(['held ACTIVITY_STATE', 'PROCESS=1']);
        expect(ch.values).toMatchObject({ACTIVITY_STATE: 2, PROCESS: 1});
    });

    it('a lock: Unlock superseded by Lock - the late unlocking is held', () => {
        const desc: Description = {STATE: {TYPE: 'BOOL', OPERATIONS: 7, CONTROL: 'LOCK.STATE'}, OPEN: {TYPE: 'ACTION', OPERATIONS: 2, CONTROL: 'LOCK.OPEN'}, DIRECTION: bidcosBlind.DIRECTION!, WORKING: bidcosBlind.WORKING!};
        const lock = classify(desc);
        expect(lock.widget).toBe('lock');
        const {s, report, shown} = channel(lock, {STATE: false, DIRECTION: 0, WORKING: false}, desc);
        s.superseded('r', {key: 'STATE', value: true}, 'down', 0);
        report('STATE', true, 300);
        report('DIRECTION', 1, 300);
        report('WORKING', true, 300);
        report('DIRECTION', 2, 400);
        expect(shown).toEqual(['held STATE', 'held DIRECTION', 'held WORKING', 'DIRECTION=2']);
    });

    it('a new action without a direction holds only the old target', () => {
        const {s, report, shown} = channel(blind, {LEVEL: 0.3, ACTIVITY_STATE: 3, PROCESS: 0}, hmipBlind);
        s.superseded('r', {key: 'LEVEL', value: 1}, undefined, 0);
        report('LEVEL', 1, 100);
        report('ACTIVITY_STATE', 1, 100);
        expect(shown).toEqual(['held LEVEL', 'ACTIVITY_STATE=1']);
    });
});
