import {describe, expect, it} from 'vitest';
import {balancedRows, spansOf, trackColumns} from './balance';

// occulited B-214: a card grid whose last row would hold one card alone
describe('balancedRows', () => {
    it('leaves a grid alone whose last row holds more than one card, or is full', () => {
        expect(balancedRows(6, 3)).toBeNull();
        expect(balancedRows(8, 3)).toBeNull();
        expect(balancedRows(9, 3)).toBeNull();
        expect(balancedRows(6, 2)).toBeNull();
        expect(balancedRows(3, 4)).toBeNull();
    });
    it('leaves one column and a single card alone', () => {
        expect(balancedRows(7, 1)).toBeNull();
        expect(balancedRows(1, 3)).toBeNull();
        expect(balancedRows(0, 3)).toBeNull();
    });
    it('a Pi\'s seven panels in three columns: 3 + 2 + 2', () => {
        expect(balancedRows(7, 3)).toEqual([3, 2, 2]);
    });
    it('rows of nearly equal length, the longer ones first', () => {
        expect(balancedRows(4, 3)).toEqual([2, 2]);
        expect(balancedRows(10, 3)).toEqual([3, 3, 2, 2]);
        expect(balancedRows(13, 3)).toEqual([3, 3, 3, 2, 2]);
        expect(balancedRows(5, 4)).toEqual([3, 2]);
        expect(balancedRows(9, 4)).toEqual([3, 3, 3]);
    });
    it('an odd count in two columns: the last card has its row', () => {
        expect(balancedRows(7, 2)).toEqual([2, 2, 2, 1]);
        expect(balancedRows(3, 2)).toEqual([2, 1]);
    });
    it('holds every card, in no more columns than there are', () => {
        for (let cols = 2; cols <= 6; cols++) {
            for (let n = 2; n <= 40; n++) {
                const rows = balancedRows(n, cols);
                if (!rows) continue;
                expect(rows.reduce((a, b) => a + b, 0)).toBe(n);
                expect(Math.max(...rows)).toBeLessThanOrEqual(cols);
                // one card alone only where two columns leave no other way
                if (cols > 2) expect(Math.min(...rows)).toBeGreaterThan(1);
            }
        }
    });
});

describe('trackColumns', () => {
    it('counts as repeat(auto-fill, minmax(min(300px, 100%), 1fr)) does', () => {
        expect(trackColumns(1240, 300, 12)).toBe(4);
        expect(trackColumns(1235, 300, 12)).toBe(3);
        expect(trackColumns(924, 300, 12)).toBe(3);
        expect(trackColumns(923, 300, 12)).toBe(2);
        expect(trackColumns(611, 300, 12)).toBe(1);
        expect(trackColumns(280, 300, 12)).toBe(1);
        expect(trackColumns(0, 300, 12)).toBe(1);
    });
});

describe('spansOf', () => {
    it('3 + 2 + 2 is a grid of six columns: spans of two, then of three', () => {
        expect(spansOf([3, 2, 2])).toEqual([6, [2, 2, 2, 3, 3, 3, 3]]);
    });
    it('2 + 2 + 2 + 1: the last card spans both columns', () => {
        expect(spansOf([2, 2, 2, 1])).toEqual([2, [1, 1, 1, 1, 1, 1, 2]]);
    });
    it('rows of one length need no wider grid', () => {
        expect(spansOf([3, 3, 3])).toEqual([3, [1, 1, 1, 1, 1, 1, 1, 1, 1]]);
    });
});
