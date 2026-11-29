// occulited task 201: the homebrew devices' channel kinds (OpenCCU-Base#414, JP-HB-Devices) on existing tiles - FAN,
// SERVO and AIRFLAP as dimmers, the window opener JPWND as a blind, the garage door's opener as a door opener with its
// state as a contact and its climate as a reading, the IR/RFID/iButton keys as keys, the enum states (pet flap,
// threshold switches) as a state reading. The descriptions are the real ones (test/fixtures/hb-channel-descriptions.json).
import {describe, expect, it} from 'vitest';
import {classify, isOn, mainAction, stateText, valueWord, withUnit, type Description} from './channels';
import {stateIcon} from './stateicons';
import {hasDuration} from './duration';
import hb from '../../../test/fixtures/hb-channel-descriptions.json';

const t = (k: string, p?: Record<string, string>) => k.replace(/\{(\w+)\}/g, (_, n) => p?.[n] ?? '');
type Fixture = {device: string; channel: number; type: string; desc: Description};
const channels = hb.channels as unknown as Fixture[];
const ch = (device: string, channel: number): Fixture => {
    const c = channels.find((x) => x.device === device && x.channel === channel);
    if (!c) throw new Error(`${device}:${channel} not in the fixture`);
    return c;
};
const model = (device: string, channel: number) => {
    const c = ch(device, channel);
    return classify(c.desc, c.type);
};

describe('the homebrew channel kinds (task 201)', () => {
    it('a fan, a servo and an air flap are dimmers: a level 0..1, switched on and off from the disc', () => {
        for (const [d, n] of [['HB-OU-MOT-FAN-RPM', 1], ['HB-OU-MOT-SERVO', 1], ['HB-OU-AF-SEN-TEMP', 1]] as const) {
            const m = model(d, n);
            expect(m, d).toEqual({widget: 'dimmer', tile: 'act-open', stateKey: 'LEVEL', commandKey: 'LEVEL'});
            expect(stateText(m, {LEVEL: 0.4}, ch(d, n).desc, t)).toBe('On · 40 %');
            expect(mainAction(m, {LEVEL: 0.4})).toEqual({key: 'LEVEL', value: 0});
        }
    });
    it('the window opener moves like a blind, its disc stopping it while it moves', () => {
        const c = ch('HB-OU-MOT-WIN', 1);
        const m = classify(c.desc, c.type);
        expect(m).toEqual({widget: 'blind', tile: 'act-open', stateKey: 'LEVEL', commandKey: 'STOP'});
        expect(mainAction(m, {LEVEL: 0}, c.desc)).toEqual({key: 'LEVEL', value: 1});
        expect(mainAction(m, {LEVEL: 0.3, DIRECTION: 1, WORKING: true}, c.desc)).toEqual({key: 'STOP', value: true});
    });
    it('the garage door: the opener is a door opener, the state a contact, the climate a reading', () => {
        const opener = model('HB-GD-Sw1-TH-TS', 3);
        expect(opener).toEqual({widget: 'door', tile: 'act', stateKey: 'STATE', commandKey: 'STATE'});
        expect(mainAction(opener, {STATE: false})).toEqual({key: 'STATE', value: true});
        const state = ch('HB-GD-Sw1-TH-TS', 2);
        const sm = classify(state.desc, state.type);
        expect(sm).toEqual({widget: 'contact', tile: 'read', stateKey: 'STATE', commandKey: ''});
        expect(stateText(sm, {STATE: 1}, state.desc, t)).toBe('Tilted');
        expect(stateText(sm, {STATE: 2}, state.desc, t)).toBe('Open');
        const climate = ch('HB-GD-Sw1-TH-TS', 1);
        const cm = classify(climate.desc, climate.type);
        expect(cm.widget).toBe('reading');
        expect(stateText(cm, {TEMPERATURE: 21.46, HUMIDITY: 55}, climate.desc, t)).toBe('21.5 °C · 55 %');
    });
    it('the IR, RFID and iButton receivers\' keys are keys, pressed from the disc; their learn state is not the tile', () => {
        for (const [d, n] of [['HB-IR-Rcv-RC', 1], ['HB-UNI-Sen-RFID-RC', 1], ['HB-IBUT-8', 1]] as const) {
            const m = model(d, n);
            expect(m, d).toEqual({widget: 'button', tile: 'act', stateKey: 'PRESS_SHORT', commandKey: 'PRESS_SHORT'});
            expect(mainAction(m, {})).toEqual({key: 'PRESS_SHORT', value: true});
        }
    });
    it('the enum states read as their value\'s name, lit past the list\'s first value, with how long', () => {
        const cases: [string, number, number, string][] = [
            ['HB-UNI-Sen-PF-SC', 1, 1, 'Open inwards'],
            ['HB-UNI-Sen-PF-SC', 1, 2, 'Open outwards'],
            ['HB-UNI-Sen-LDR-SC', 1, 1, 'Bright'],
            ['HB-RC-4-Dis-TH-CRG', 6, 1, 'Charging'],
            ['HB-UNI-Sen-TEMP-SC', 1, 0, 'No supply'],
            ['HB-UNI-Sen-TEMP-SC', 2, 1, 'Above the threshold'],
        ];
        for (const [d, n, v, word] of cases) {
            const c = ch(d, n);
            const m = classify(c.desc, c.type);
            expect(m, d).toEqual({widget: 'state', tile: 'read', stateKey: 'STATE', commandKey: ''});
            expect(stateText(m, {STATE: v}, c.desc, t), d).toBe(word);
            expect(isOn(m, {STATE: v}, c.desc)).toBe(v > 0);
            expect(stateIcon({model: m, values: {STATE: v}, desc: c.desc})).toMatchObject({name: 'message_notice', tone: v > 0 ? 'on' : ''});
            expect(hasDuration(m)).toBe(true);
        }
    });
    it('the USB power meter reads its voltage with the unit', () => {
        const c = ch('HB-ES-PMSw1-USB', 2);
        const m = classify(c.desc, c.type);
        expect(m).toEqual({widget: 'reading', tile: 'read', stateKey: 'VOLTAGE', commandKey: ''});
        expect(stateText(m, {VOLTAGE: 5012, CURRENT: 300}, c.desc, t)).toBe('5012 mV');
    });
    it('the standard kinds in the homebrew descriptions keep their tiles', () => {
        expect(model('HB-LC-Bl1-FM-BAT', 1).widget).toBe('blind');
        expect(model('HB-LC-Dim5PWM-CV', 1).widget).toBe('dimmer');
        expect(model('HB-Sw1-TH-SC', 2).widget).toBe('contact');
        expect(model('HB-Sec-RHS-3', 1).widget).toBe('contact');
        expect(model('HB-EPTR-DPM', 1).widget).toBe('switch');
        expect(model('HB-OU-RGB-TEALIGHT-BAT', 2).widget).toBe('color');
    });
    it('a value word: the list\'s name, a known one translated, another lower case; a value without a list as it is', () => {
        expect(valueWord(['A_B', 'CRGON'], 0, t)).toBe('a b');
        expect(valueWord(['A_B', 'CRGON'], '1', t)).toBe('Charging');
        expect(valueWord(undefined, 'PWRON', t)).toBe('Supply on');
        expect(valueWord(undefined, true, t)).toBe('On');
        expect(valueWord(undefined, false, t)).toBe('Off');
        expect(valueWord(undefined, undefined, t)).toBe('');
        expect(valueWord([], 7, t)).toBe('7');
        expect(withUnit(3, ' mm ')).toBe('3 mm');
        expect(withUnit(3, undefined)).toBe('3');
    });
});
