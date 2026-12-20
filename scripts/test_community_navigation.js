// Run with: node --test scripts/test_community_navigation.js
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { join } = require('node:path');
const test = require('node:test');
const { runInNewContext } = require('node:vm');

const bridge = readFileSync(join(__dirname, '../internal/web/static/external-app.js'), 'utf8');
const sdk = readFileSync(join(__dirname, '../internal/preview/data.js'), 'utf8');
const origin = 'https://cave.example';
const root = '/shared/library';
const book = root + '/p/book';
const oldRoot = '/shared/old-library';
const oldBook = oldRoot + '/p/agent--old-book';
const opaqueBook = root + '/p/agent--old-book';

function fixture({ activation = true, community = true } = {}) {
    const navigations = [];
    const tabs = [];
    const openLink = { removeAttribute() { delete this.href; } };
    const panel = {
        dataset: { blockedSchemes: '^(javascript|data)$' },
        querySelector: selector => ({
            '[data-app-host]': {},
            '[data-open-app]': openLink,
            '[data-load-app]': { addEventListener() {} },
            '[data-app-frame]': { replaceChildren() {} },
        })[selector],
        addEventListener() {},
        showModal() { this.open = true; },
    };
    const frame = {
        contentWindow: {},
        closest: selector => community && selector === '.community' ? {
            querySelectorAll: selector => selector === 'a[data-cave-page-link]'
                ? [[root, oldRoot], [book, oldBook + ' ' + opaqueBook]].map(([path, legacy]) => ({
                    getAttribute: name => ({ href: path, 'data-cave-legacy-paths': legacy })[name] ?? null,
                })) : [],
        } : null,
    };
    let message;
    runInNewContext(bridge, {
        URL,
        location: { origin, assign: path => navigations.push(path) },
        navigator: { userActivation: { isActive: activation } },
        document: { getElementById: () => panel, querySelectorAll: () => [frame] },
        window: {
            addEventListener(type, listener) { if (type === 'message') message = listener; },
            open: (...args) => tabs.push(args),
        },
    });
    return {
        navigations, tabs, panel, openLink,
        click(url, event = {}, newTab = false) {
            message({ origin: 'null', source: frame.contentWindow, data: { type: 'cave:page-link', url, newTab }, ...event });
        },
    };
}

test('an activated preview can open a child or ancestor offered by the Cave shell', () => {
    const { click, navigations, panel } = fixture();
    click(origin + book);
    click(origin + root);
    assert.deepEqual(navigations, [book, root]);
    assert.equal(panel.open, undefined);
});

test('legacy canvas links navigate to the exact canonical child or ancestor', () => {
    const { click, navigations, panel } = fixture();
    click(origin + oldBook);
    click(origin + opaqueBook);
    click(origin + oldRoot);
    assert.deepEqual(navigations, [book, book, root]);
    assert.equal(panel.open, undefined);
});

test('a new-tab request opens only the canonical linked destination without an opener', () => {
    const { click, navigations, tabs, panel } = fixture();
    click(origin + oldBook, {}, true);
    assert.deepEqual(tabs, [[book, '_blank', 'noopener,noreferrer']]);
    assert.deepEqual(navigations, []);
    assert.equal(panel.open, undefined);
});

test('only exact public destinations bypass the existing link warning', () => {
    for (const url of [
        origin + book + '?view=draft', origin + book + '?', origin + book + '#reader',
        origin + oldBook + '?view=draft', origin + oldRoot + '/p/agent--unlisted',
        origin + root + '/p/unlisted', origin + '/shared/other/p/book', origin + '/directory',
        'https://preview.example/live/library/book.html', 'https://example.org/',
    ]) {
        const { click, navigations, tabs, panel, openLink } = fixture();
        click(url, {}, true);
        assert.deepEqual(navigations, [], url);
        assert.deepEqual(tabs, [], url);
        assert.equal(panel.open, true, url);
        assert.equal(openLink.href, url);
    }
    const { click, navigations, panel } = fixture({ community: false });
    click(origin + book);
    assert.deepEqual(navigations, []);
    assert.equal(panel.open, true);
});

test('the bridge still requires a trusted source frame and active user gesture', () => {
    for (const [options, event] of [[{}, { source: {} }], [{}, { origin }], [{ activation: false }, {}]]) {
        const { click, navigations, tabs, panel } = fixture(options);
        click(origin + book, event, true);
        assert.deepEqual(navigations, []);
        assert.deepEqual(tabs, []);
        assert.equal(panel.open, undefined);
    }
});

test('the SDK carries the modifier only for the matching real anchor click', () => {
    const messages = [];
    const window = {};
    let onClick;
    class Anchor {
        constructor(href) { this.href = href; }
    }
    runInNewContext(sdk, {
        URL, window, HTMLAnchorElement: Anchor, Event: { NONE: 0 },
        document: { currentScript: { src: origin + '/.cave/data.js' } },
        location: { hash: '', pathname: '/' },
        parent: { postMessage: data => messages.push(data) },
        addEventListener: (type, fn) => { if (type === 'click') onClick = fn; },
    });
    const href = origin + book;
    const click = { button: 0, isTrusted: true, eventPhase: 2, composedPath: () => [{}, new Anchor(href)] };
    for (const [fields, url, expected] of [
        [{ ctrlKey: true }, href, true], [{ metaKey: true }, href, true],
        [{}, href, false], [{ ctrlKey: true, isTrusted: false }, href, false],
        [{ ctrlKey: true, eventPhase: 0 }, href, false], [{ ctrlKey: true }, origin + root, false],
    ]) {
        onClick?.({ ...click, ...fields });
        window.cave.openLink(url);
        assert.equal(messages.at(-1).newTab === true, expected);
    }
});
