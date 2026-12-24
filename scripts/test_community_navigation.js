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

const sister = root + '/p/another-shelf-book';
const previewOrigin = 'https://preview.example';

function fixture({ activation = true, lang = 'en' } = {}) {
    const navigations = [];
    const tabs = [];
    const appHost = {};
    const openLink = { removeAttribute() { delete this.href; } };
    const caveNotice = { hidden: true }, offsiteNotice = { hidden: false };
    const panel = {
        dataset: { blockedSchemes: '^(javascript|data)$', previewOrigin },
        querySelector: selector => ({
            '[data-app-host]': appHost,
            '[data-open-app]': openLink,
            '[data-load-app]': { addEventListener() {} },
            '[data-app-frame]': { replaceChildren() {} },
        })[selector],
        querySelectorAll: selector => selector === '[data-cave-notice]' ? [caveNotice] : [offsiteNotice],
        addEventListener() {},
        showModal() { this.open = true; },
    };
    const frame = { contentWindow: {} };
    let message;
    runInNewContext(bridge, {
        URL,
        location: { origin, protocol: "https:", host: "cave.example", assign: path => navigations.push(path) },
        navigator: { userActivation: { isActive: activation } },
        document: { documentElement: { lang }, getElementById: () => panel, querySelectorAll: () => [frame] },
        window: {
            addEventListener(type, listener) { if (type === 'message') message = listener; },
            open: (...args) => tabs.push(args),
        },
    });
    return {
        navigations, tabs, panel, openLink, caveNotice, offsiteNotice, appHost,
        click(url, event = {}, newTab = false) {
            message({ origin: 'null', source: frame.contentWindow, data: { type: 'cave:page-link', url, newTab }, ...event });
        },
    };
}

test('ordinary app-origin links navigate directly, including other communities and account pages', () => {
    const { click, navigations, panel } = fixture();
    const destinations = [root, book, sister, '/shared/other', '/shared/other/p/work?lang=en#section',
        '/members/733012d0-838d-4b70-b378-52491b94404f', '/personal',
        '/login?next=forum', '/forum', '/directory', '/not-found'].map(path => origin + path);
    for (const href of destinations) click(href);
    assert.deepEqual(navigations, destinations);
    assert.equal(panel.open, undefined);
});

test('old HTTP app URLs upgrade without trusting other ports', () => {
    const { click, navigations, panel } = fixture();
    click('http://cave.example/shared/library?lang=en#chapter');
    assert.deepEqual(navigations, [origin + '/shared/library?lang=en#chapter']);
    assert.equal(panel.open, undefined);
    click('http://cave.example:8080/');
    assert.equal(panel.open, true);
});

test('public reader links work across every community and personal publication', () => {
    const { click, navigations, tabs, panel } = fixture();
    const passage = previewOrigin + '/live/other-work/section/reader.html#passage-1';
    const plainText = previewOrigin + '/live/personal-work/733012d0-838d-4b70-b378-52491b94404f/full.txt';
    click(passage);
    click(plainText, {}, true);
    assert.deepEqual(navigations, [passage]);
    assert.deepEqual(tabs, [[plainText, '_blank', 'noopener,noreferrer']]);
    assert.equal(panel.open, undefined);
});

test('a standalone HTML reader inherits the shell language unless requested explicitly', () => {
    const { click, navigations, panel } = fixture({ lang: 'zh-CN' });
    const viewer = previewOrigin + '/live/agent--book/figures.html';
    const text = previewOrigin + '/live/agent--book/full.txt';
    click(viewer + '#passage-1');
    click(viewer + '?lang=en#passage-2');
    click(text);
    assert.deepEqual(navigations, [viewer + '?lang=zh-CN#passage-1', viewer + '?lang=en#passage-2', text]);
    assert.equal(panel.open, undefined);
});

test('the app handles legacy redirects, and new tabs have no opener', () => {
    const { click, navigations, tabs, panel } = fixture();
    click(origin + oldRoot + "/p/book");
    click(origin + oldRoot);
    click(origin + book + '#reader', {}, true);
    assert.deepEqual(navigations, [origin + oldRoot + "/p/book", origin + oldRoot]);
    assert.deepEqual(tabs, [[origin + book + '#reader', '_blank', 'noopener,noreferrer']]);
    assert.equal(panel.open, undefined);
});

test('off-site links still warn', () => {
    for (const url of ['https://preview.example:444/live/reader/index.html', 'https://preview.example.org/live/reader/index.html',
        'https://cave.example.org/', 'https://cave.example:444/', 'https://example.org/', 'mailto:reader@example.org']) {
        const { click, navigations, tabs, panel, openLink, caveNotice, offsiteNotice } = fixture();
        click(url, {}, true);
        assert.deepEqual(navigations, [], url);
        assert.deepEqual(tabs, [], url);
        assert.equal(panel.open, true, url);
        assert.equal(openLink.href, url);
        assert.equal(caveNotice.hidden, true);
        assert.equal(offsiteNotice.hidden, false);
    }
});

test('private tools and auto-read destinations require a trusted Cave confirmation, not an external warning', () => {
    for (const path of ['/personal?view=draft#chat-heading', '/shared/other?thread=example',
        '/personal?view=published&view=draft', '/members/public?message=example', '/notifications', '/notific%61tions',
        '/threads/example', '/pages/example/editor', '/pages/example/threads', '/pages/example/source/draft',
        '/pages/example/draft/submission', oldBook, opaqueBook]) {
        const { click, navigations, tabs, panel, openLink, caveNotice, offsiteNotice } = fixture();
        click(origin + path);
        assert.deepEqual(navigations, [], path);
        assert.deepEqual(tabs, [], path);
        assert.equal(panel.open, true, path);
        assert.equal(openLink.href, origin + path);
        assert.equal(openLink.target, '_self');
        assert.equal(caveNotice.hidden, false);
        assert.equal(offsiteNotice.hidden, true);
    }
});

test('non-reader and protected preview routes ask for Cave confirmation without showing the private path', () => {
    for (const pathname of ['/p/private-preview/index.html', '/merge/private-preview/index.html', '/live/book/.cave/data.js', '/live/book/nested/']) {
        const { click, navigations, panel, caveNotice, offsiteNotice, appHost } = fixture();
        click(previewOrigin + pathname);
        assert.deepEqual(navigations, []);
        assert.equal(panel.open, true);
        assert.equal(caveNotice.hidden, false);
        assert.equal(offsiteNotice.hidden, true);
        assert.equal(appHost.textContent, "preview.example");
    }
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
