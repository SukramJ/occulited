// The check of a system update at the first start after it (openccu-lite task 532), as
// GET /system-update's `health` and GET /system-update/history carry it, and its words. Pure
// logic - no DOM, no fetch - so vitest runs it in node.

export interface UpdateProblem {
    /** version, boot-version, addon-missing, addon-inactive, config-changed, config-missing, unit-failed, root-writable */
    code: string;
    /** the addon, the file or the unit */
    subject?: string;
    expected?: string;
    found?: string;
}

export interface UpdateResult {
    started: string;
    checked: string;
    file: string;
    /** the version that ran before, the one the update was to install, the one that runs now */
    from: string;
    target?: string;
    to: string;
    ok: boolean;
    problems: UpdateProblem[];
    acknowledged: boolean;
}

export interface UpdateHealth {
    latest: UpdateResult | null;
    /** an update was installed and its check has not run yet */
    pending: boolean;
}

type T = (key: string, params?: Record<string, string | number>) => string;

/** The version an update's result is about: the one it was to install, else the one that runs. */
export const resultVersion = (r: UpdateResult): string => r.target || r.to;

/** One problem in words. An unknown code is shown as it is, with its subject: nothing is hidden. */
export function problemText(p: UpdateProblem, t: T): string {
    const subject = p.subject ?? '';
    switch (p.code) {
        case 'version':
            return t('The system runs {found}, not {expected}: the update was not installed. The recovery system\'s messages are in the log.', {found: p.found ?? '', expected: p.expected ?? ''});
        case 'boot-version':
            return t('The boot partition carries {found}, the system runs {expected}: the update was written only in part.', {found: p.found ?? '', expected: p.expected ?? ''});
        case 'addon-missing':
            return t('The addon {id} is no longer installed.', {id: subject});
        case 'addon-inactive':
            return t('The addon {id} ran before the update and does not run now.', {id: subject});
        case 'config-changed':
            return t('{file} has changed.', {file: subject});
        case 'config-missing':
            return t('{file} is gone.', {file: subject});
        case 'unit-failed':
            return t('The service {unit} has failed.', {unit: subject});
        case 'root-writable':
            return t('The system partition is mounted writable.');
    }
    return [p.code, subject].filter(Boolean).join(' ');
}

/** The headline of a result. */
export function resultHeadline(r: UpdateResult, t: T): string {
    const v = resultVersion(r);
    if (r.ok) return t('The update to {v} succeeded.', {v});
    // the version did not arrive: that is the news, whatever else differs
    if (r.problems.some((p) => p.code === 'version')) return t('The update to {v} was not installed.', {v});
    return t('The update to {v} is installed, but something differs from before:', {v});
}

/** A history row's outcome in a few words. */
export function resultSummary(r: UpdateResult, t: T): string {
    if (r.ok) return t('succeeded');
    if (r.problems.some((p) => p.code === 'version')) return t('not installed');
    return r.problems.length === 1 ? t('1 difference') : t('{n} differences', {n: r.problems.length});
}
