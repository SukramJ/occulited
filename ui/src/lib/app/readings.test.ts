// occulited task 202: a generic readings tile for a channel whose values carry no CONTROL Control knows - a distance, a
// fill level, a pH, dust, a weight. The first value on the tile with its unit and its age; all values in the sheet. It
// helps stock devices too (the HM-Sen-Wa-Od, whose reading kind lacks the table's keys; the water and rain sensors'
// states). The homebrew descriptions are the real ones (test/fixtures/hb-channel-descriptions.json).
import {describe, expect, it} from 'vitest';
import {classify, isOn, readingKeys, readingLabel, readingsOf, readingText, shown, stateText, type Description} from './channels';
import {durationLine, hasDuration, sinceLine} from './duration';
import {stateIcon} from './stateicons';
import hb from '../../../test/fixtures/hb-channel-descriptions.json';

const t = (k: string) => ({On: 'An', Off: 'Aus'})[k] ?? k;
type Fixture = {device: string; channel: number; type: string; desc: Description};
const channels = hb.channels as unknown as Fixture[];
const ch = (device: string, channel: number, has?: string): Fixture => {
    const c = channels.find((x) => x.device === device && x.channel === channel && (!has || has in x.desc));
    if (!c) throw new Error(`${device}:${channel} not in the fixture`);
    return c;
};

describe('the generic readings tile (task 202)', () => {
    it('the homebrew sensors without a CONTROL: the first value, a supply voltage only when there is nothing else', () => {
        const cases: [string, number, string][] = [
            ['HB-UNI-Sen-DIST-TOF', 1, 'DISTANCE'],
            ['HB-UNI-Sen-LEV-US', 1, 'FILLING_LEVEL'],
            ['HB-UNI-Sen-DUST', 1, 'HB_PM25_AVG'],
            ['HB-UNI-Sen-WEIGHT', 1, 'HB_WEIGHT'],
            ['HB-UNI-Sen-PRESS-SC', 1, 'UNI_PRESSURE'],
            ['HB-UNI-Sen-CAP-MOIST', 1, 'OPERATING_VOLTAGE'],
        ];
        for (const [d, n, key] of cases) {
            const c = ch(d, n);
            const m = classify(c.desc, c.type);
            expect(m, d).toEqual({widget: 'readings', tile: 'read', stateKey: key, commandKey: ''});
            expect(isOn(m, {}, c.desc)).toBe(false);
            expect(hasDuration(m)).toBe(true);
            expect(stateIcon({model: m, values: {}, desc: c.desc}).svg).toMatch(/^<svg/);
        }
    });
    it('a temperature sensor with more values keeps its reading tile and lists the rest in the sheet', () => {
        const ph = ch('HB-UNI-Sen-PH', 1);
        const m = classify(ph.desc, ph.type);
        expect(m).toEqual({widget: 'reading', tile: 'read', stateKey: 'TEMPERATURE', commandKey: ''});
        expect(readingsOf(m, ph.desc)).toEqual(expect.arrayContaining(['HB_PH', 'TEMPERATURE']));
    });
    it('every homebrew channel gets a tile but one that only takes a text (a display\'s SUBMIT)', () => {
        const without = channels.filter((c) => !shown({desc: c.desc, model: classify(c.desc, c.type)})).map((c) => `${c.device}:${c.channel}`);
        expect(without).toEqual(['HB-DIS-EP-42BW:11']);
    });
    it('the tile says the value with its unit, a list\'s value by its name, a truth value as on/off', () => {
        const lev = ch('HB-UNI-Sen-LEV-US', 1, 'FILLING_HEIGHT');
        const m = classify(lev.desc, lev.type);
        const unit = lev.desc.FILLING_LEVEL!.UNIT;
        expect(stateText(m, {FILLING_LEVEL: 63}, lev.desc, t)).toBe(`63 ${unit}`);
        expect(stateText(m, {}, lev.desc, t)).toBe('');
        expect(readingText({TYPE: 'FLOAT', UNIT: 'V'}, 2.9, t)).toBe('2.9 V');
        expect(readingText({TYPE: 'FLOAT', UNIT: 'V'}, 2.9, t, 'de')).toBe('2,9 V');
        expect(readingText({TYPE: 'FLOAT', UNIT: 'hPa'}, 1013.25, t)).toBe('1013.3 hPa');
        expect(readingText({TYPE: 'FLOAT'}, 7.123, t)).toBe('7.12');
        expect(readingText({TYPE: 'INTEGER', UNIT: 'mm'}, '1234', t)).toBe('1234 mm');
        expect(readingText({TYPE: 'FLOAT', UNIT: '100%'}, 0.42, t)).toBe('42 %');
        expect(readingText({TYPE: 'ENUM', VALUE_LIST: ['DRY', 'WET']}, 1, t)).toBe('wet');
        expect(readingText({TYPE: 'BOOL'}, true, t)).toBe('An');
        expect(readingText({TYPE: 'BOOL'}, false, t)).toBe('Aus');
        expect(readingText({TYPE: 'STRING'}, 'x', t)).toBe('x');
        expect(readingText(undefined, null, t)).toBe('');
    });
    it('the sheet lists every reading in the description\'s order, without the maintenance and helper ones', () => {
        const lev = ch('HB-UNI-Sen-LEV-US', 1, 'LOWBAT');
        const m = classify(lev.desc, lev.type);
        expect(readingsOf(m, lev.desc)).toEqual(['FILLING_LEVEL', 'FILLING_LITER', 'BATTERY_VOLTAGE', 'FILLING_HEIGHT']);
        expect(readingsOf({widget: 'switch', tile: 'act', stateKey: 'STATE', commandKey: 'STATE'}, lev.desc)).toEqual([]);
        expect(readingLabel('FILLING_LITER')).toBe('Filling liter');
        expect(readingLabel('HB_PH')).toBe('PH');
        expect(readingLabel('HB_PM25_AVG')).toBe('PM25 avg');
        expect(readingLabel('LUX')).toBe('LUX');
    });
    it('only readable numbers, truth values and lists that are visible: no FLAGS-hidden, internal or written-only ones', () => {
        const d: Description = {
            A: {TYPE: 'FLOAT', OPERATIONS: 5}, B: {TYPE: 'FLOAT', OPERATIONS: 2}, C: {TYPE: 'STRING', OPERATIONS: 5}, D: {TYPE: 'ACTION', OPERATIONS: 2},
            E: {TYPE: 'INTEGER', OPERATIONS: 1, FLAGS: 0}, F: {TYPE: 'INTEGER', OPERATIONS: 1, FLAGS: 3}, G: {TYPE: 'BOOL', OPERATIONS: 4, FLAGS: 9},
            ERROR_OVERHEAT: {TYPE: 'BOOL', OPERATIONS: 5}, RSSI_DEVICE: {TYPE: 'INTEGER', OPERATIONS: 5}, H: {TYPE: 'ENUM', OPERATIONS: 5, CONTROL: 'NONE'},
            I: {TYPE: 'FLOAT', OPERATIONS: 5, CONTROL: 'WEEK_PROFILE.X'},
        };
        expect(readingKeys(d)).toEqual(['A', 'G', 'H']);
        expect(readingKeys(d, true)).toEqual(['A', 'G', 'H', 'I']);
        expect(readingKeys(undefined)).toEqual([]);
    });
    it('stock devices: the HM-Sen-Wa-Od\'s fill level (a reading kind without the table\'s keys), the water sensor\'s state', () => {
        // the shapes of rf_sen_wa_od.xml and rf_sec_wds.xml (OpenCCU-Base) as getParamsetDescription gives them
        const waOd: Description = {INSTALL_TEST: {TYPE: 'ACTION', OPERATIONS: 2, FLAGS: 3}, FILLING_LEVEL: {CONTROL: 'CAPACITIVE_FILLING_LEVEL_SENSOR.FILLING_LEVEL', TYPE: 'INTEGER', OPERATIONS: 5, UNIT: '%', FLAGS: 1}};
        const m = classify(waOd, 'CAPACITIVE_FILLING_LEVEL_SENSOR');
        expect(m).toEqual({widget: 'readings', tile: 'read', stateKey: 'FILLING_LEVEL', commandKey: ''});
        expect(stateText(m, {FILLING_LEVEL: 70}, waOd, t)).toBe('70 %');
        expect(readingsOf(m, waOd)).toEqual(['FILLING_LEVEL']);
        const wds: Description = {STATE: {TYPE: 'ENUM', OPERATIONS: 5, VALUE_LIST: ['DRY', 'WET', 'WATER'], FLAGS: 1}, LOWBAT: {CONTROL: 'NONE', TYPE: 'BOOL', OPERATIONS: 5, FLAGS: 9}};
        const w = classify(wds, 'WATERDETECTIONSENSOR');
        expect(w.widget).toBe('readings');
        expect(stateText(w, {STATE: 2}, wds, t)).toBe('water');
        // a smoke detector's DANGER on a channel that is no smoke detector stays without a tile (task 104)
        expect(classify({STATE: {CONTROL: 'DANGER.STATE', OPERATIONS: 5, TYPE: 'BOOL'}}, 'ALARM_COND_SWITCH_TRANSMITTER').widget).toBe('none');
    });
    it('the tile says how old the value is, the sheet when it changed', () => {
        const m = {widget: 'readings', tile: 'read', stateKey: 'DISTANCE', commandKey: ''} as const;
        const now = Date.parse('2026-11-29T12:00:00Z');
        expect(durationLine(m, {}, '2026-11-29T11:55:00Z', now, 'en')).toBe('5 min ago');
        expect(durationLine(m, {}, '2026-11-29T11:55:00Z', now, 'de')).toBe('vor 5 Min');
        expect(durationLine(m, {}, '2026-11-29T11:59:40Z', now, 'en')).toBe('just now');
        expect(durationLine(m, {}, '2026-11-29T11:59:40Z', now, 'de')).toBe('gerade eben');
        expect(durationLine(m, {}, undefined, now, 'en')).toBe('');
        expect(sinceLine(m, {}, '2026-11-29T11:55:00Z', 'en', new Date(now))).toMatch(/^changed on /);
        expect(sinceLine(m, {}, '2026-11-29T11:55:00Z', 'de', new Date(now))).toMatch(/^geändert am /);
    });
});
