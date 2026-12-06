/*
 * occulited B-214: a card grid whose last row would hold one card alone. The Status page's
 * Utilisation section has seven panels on a Raspberry Pi; in the three columns of a desktop window
 * that is 3 + 3 + 1, Carrier sense by itself under the others. Such a grid is laid out in rows of
 * nearly equal length instead (3 + 2 + 2, the cards of a shorter row wider); where even that leaves
 * one card alone (an odd count in two columns), it takes its whole row. Every other count keeps the
 * plain track of the style sheet, which the component cards below share (task 54).
 */

/**
 * How many cards each row holds, or null when the plain grid is fine: n cards in at most cols
 * columns leave no card alone in the last row.
 */
export function balancedRows(n: number, cols: number): number[] | null {
    if (cols < 2 || n < 2 || n % cols !== 1) return null;
    const rows = Math.ceil(n / cols);
    const base = Math.floor(n / rows);
    const longer = n % rows;
    return Array.from({length: rows}, (_, i) => (i < longer ? base + 1 : base));
}

/** The columns an auto-fill track of at least min px gives a grid of this width (as CSS counts them). */
export function trackColumns(width: number, min: number, gap: number): number {
    if (width <= 0) return 1;
    return Math.max(1, Math.floor((width + gap) / (Math.min(min, width) + gap)));
}

const gcd = (a: number, b: number): number => (b ? gcd(b, a % b) : a);

/** The grid's column count and each card's span for these rows: [columns, span per card]. */
export function spansOf(rows: readonly number[]): [number, number[]] {
    const columns = rows.reduce((l, r) => (l * r) / gcd(l, r), 1);
    return [columns, rows.flatMap((r) => Array.from({length: r}, () => columns / r))];
}

export interface BalanceOptions {
    /** the track's minimum width in px, as in the grid's own grid-template-columns */
    min: number;
}

/** The Svelte action: use:balance={{min: 300}} on the grid. */
export function balance(node: HTMLElement, o: BalanceOptions) {
    let opt = o;
    let applied = '';
    const layout = () => {
        const cards = Array.from(node.children) as HTMLElement[];
        const gap = parseFloat(getComputedStyle(node).columnGap) || 0;
        const rows = balancedRows(cards.length, trackColumns(node.clientWidth, opt.min, gap));
        const key = rows ? rows.join('+') : '';
        // the cards may have changed under the same rows (one gone, one new): their spans are set anyway
        if (!rows) {
            if (applied) {
                node.style.gridTemplateColumns = '';
                for (const c of cards) c.style.gridColumn = '';
            }
            delete node.dataset.balanced;
        } else {
            const [columns, spans] = spansOf(rows);
            node.style.gridTemplateColumns = `repeat(${columns}, minmax(0, 1fr))`;
            cards.forEach((c, i) => (c.style.gridColumn = `span ${spans[i]}`));
            node.dataset.balanced = key;
        }
        applied = key;
    };
    const resize = typeof ResizeObserver === 'undefined' ? undefined : new ResizeObserver(layout);
    const children = typeof MutationObserver === 'undefined' ? undefined : new MutationObserver(layout);
    resize?.observe(node);
    children?.observe(node, {childList: true});
    layout();
    return {
        update(n: BalanceOptions) {
            opt = n;
            layout();
        },
        destroy() {
            resize?.disconnect();
            children?.disconnect();
        },
    };
}
