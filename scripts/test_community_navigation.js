// Run with: node --test scripts/test_community_navigation.js
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { join } = require('node:path');
const test = require('node:test');
const { runInNewContext } = require('node:vm');

const bridge = readFileSync(join(__dirname, '../internal/web/static/external-app.js'), 'utf8');
const origin = 'https://cave.example';
const root = '/shared/library';
const book = root + '/p/book';
const oldRoot = '/shared/old-library';
const oldBook = oldRoot + '/p/agent--old-book';
const opaqueBook = root + '/p/agent--old-book';

function fixture({ activation = true, community = true } = {}) {
    const navigations = [];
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
        window: { addEventListener(type, listener) { if (type === 'message') message = listener; } },
    });
    return {
        navigations, panel, openLink,
        click(url, event = {}) {
            message({ origin: 'null', source: frame.contentWindow, data: { type: 'cave:page-link', url }, ...event });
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

test('only exact public destinations bypass the existing link warning', () => {
    for (const url of [
        origin + book + '?view=draft', origin + book + '?', origin + book + '#reader',
        origin + oldBook + '?view=draft', origin + oldRoot + '/p/agent--unlisted',
        origin + root + '/p/unlisted', origin + '/shared/other/p/book', origin + '/directory',
        'https://preview.example/live/library/book.html', 'https://example.org/',
    ]) {
        const { click, navigations, panel, openLink } = fixture();
        click(url);
        assert.deepEqual(navigations, [], url);
        assert.equal(panel.open, true, url);
        assert.equal(openLink.href, url);
    }
    const { click, navigations, panel } = fixture({ community: false });
    click(origin + book);
    assert.deepEqual(navigations, []);
    assert.equal(panel.open, true);
});

test('the bridge still requires a trusted source frame and active user gesture', () => {
    for (const event of [{ source: {} }, { origin }]) {
        const { click, navigations, panel } = fixture();
        click(origin + book, event);
        assert.deepEqual(navigations, []);
        assert.equal(panel.open, undefined);
    }
    const { click, navigations, panel } = fixture({ activation: false });
    click(origin + book);
    assert.deepEqual(navigations, []);
    assert.equal(panel.open, undefined);
});
