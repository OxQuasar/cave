(() => {
    const base = new URL('./data/', document.currentScript.src);
    const name = /^[a-z][a-z0-9-]{0,31}$/;
    const uuid = /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/;
    const nonce = /^#cave-storage=([a-f0-9]{32})$/.exec(location.hash)?.[1];
    const path = location.pathname;
    const draft = path.startsWith('/p/') && !!nonce;
    const changes = new Map();
    let language;

    function getLanguage() {
        return language ??= new Promise(resolve => {
            const fallback = new URLSearchParams(location.search).get('lang') === 'zh-CN' ? 'zh-CN' : 'en';
            if (parent === window) { resolve(fallback); return; }
            const {port1, port2} = new MessageChannel();
            const timer = setTimeout(() => {
                port1.close();
                resolve(fallback);
            }, 1000);
            port1.onmessage = ({data}) => {
                clearTimeout(timer);
                port1.close();
                resolve(data === 'en' || data === 'zh-CN' ? data : fallback);
            };
            parent.postMessage({type: 'cave:page-language'}, appOrigin, [port2]);
        });
    }

    function requireName(value) {
        if (typeof value !== 'string' || !name.test(value)) throw new TypeError('Use a named Cave dataset or board.');
    }
    async function list(dataset, {limit, cursor} = {}) {
        if (limit !== undefined && (!Number.isInteger(limit) || limit < 1 || limit > 50)) {
            throw new TypeError('Cave data limit must be an integer from 1 to 50.');
        }
        if (cursor != null && typeof cursor !== 'string') throw new TypeError('Use the nextCursor returned by Cave.');
        const url = new URL(dataset, base);
        if (limit !== undefined) url.searchParams.set('limit', limit);
        if (cursor != null) url.searchParams.set('cursor', cursor);
        const response = await fetch(url, { credentials: "omit", redirect: "error" });
        if (!response.ok) throw Object.assign(new Error('Could not load Cave data.'), {status: response.status});
        return response.json();
    }
    function request(board, op, data) {
        requireName(board);
        if (!nonce || parent === window) throw new Error('Open this page inside Cave to use post actions.');
        if (op === 'action' && !navigator.userActivation.isActive) throw new Error('Start the action from a real click.');
        return new Promise((resolve, reject) => {
            const {port1, port2} = new MessageChannel();
            const timer = setTimeout(() => {
                port1.close();
                reject(new Error('No response from the Cave page shell.'));
            }, 5000);
            port1.onmessage = ({data}) => {
                clearTimeout(timer);
                if (data?.waiting) return;
                port1.close();
                if (data?.error) reject(Object.assign(new Error(data.error), {fields: data.fields, status: data.status}));
                else resolve(data);
            };
            parent.postMessage({type: 'cave:posts', op, board, data, nonce, path}, appOrigin, [port2]);
        });
    }
    async function act(board, action, id, content) {
        if (action !== 'publish' && (typeof id !== 'string' || !uuid.test(id))) throw new TypeError('Use the post ID returned by Cave.');
        const payload = JSON.stringify({action, id, content});
        if (new TextEncoder().encode(payload).length > 48 * 1024) throw new TypeError('Post is too large.');
        const result = await request(board, 'action', payload);
        if (result.status !== 'simulated') return result;
        if (!changes.has(board)) changes.set(board, new Map());
        const posts = changes.get(board);
        const target = result.id || crypto.randomUUID();
        const prior = posts.get(target);
        posts.set(target, {action: action === 'edit' && prior?.action === 'publish' ? 'publish' : action, content: result.content});
        return {status: 'simulated', id: target};
    }
    const data = Object.freeze({
        async list(dataset, options) {
            requireName(dataset);
            return list(dataset, options);
        },
    });
    const posts = Object.freeze({
        async list(board, options) {
            requireName(board);
            const pending = changes.get(board);
            let result;
            try { result = await list('posts/' + board, options); }
            catch (err) {
                if (!draft || err.status !== 404) throw err;
                await posts.access(board); // Only a declared draft board gets an empty test feed.
                result = {items: [], nextCursor: null};
            }
            if (!pending) return result;
            const items = [];
            if (!options?.cursor) {
                for (const [id, entry] of Array.from(pending).reverse()) {
                    if (entry.action === 'publish') items.push({id, alias: 'Draft test', ...entry.content});
                }
            }
            for (const post of result.items) {
                const change = pending.get(post.id);
                if (change?.action === 'delete' || change?.action === 'hide') continue;
                items.push(change?.action === 'edit' ? {...post, ...change.content} : post);
            }
            return {items, nextCursor: result.nextCursor};
        },
        async access(board, ids = []) {
            if (!Array.isArray(ids) || ids.length > 50 || ids.some(id => typeof id !== 'string' || !uuid.test(id))) throw new TypeError('Use up to 50 post IDs.');
            return request(board, 'access', ids);
        },
        publish: (board, content) => act(board, 'publish', undefined, content),
        edit: (board, id, content) => act(board, 'edit', id, content),
        delete: (board, id) => act(board, 'delete', id),
        hide: (board, id) => act(board, 'hide', id),
    });
    function open(action) {
        if (action !== 'members') throw new TypeError('Unknown Cave page action.');
        parent.postMessage({type: 'cave:page-action', action}, '*');
    }
    // Existing canvas handlers pass only a URL. Preserve modifiers for the
    // matching anchor while its real click is being dispatched.
    let modifiedClick;
    addEventListener('click', event => {
        modifiedClick = event.isTrusted && event.button === 0 && (event.ctrlKey || event.metaKey) ? event : null;
    }, true);
    function openLink(url) {
        const anchor = modifiedClick && modifiedClick.eventPhase !== Event.NONE &&
            modifiedClick.composedPath().find(node => node instanceof HTMLAnchorElement);
        const newTab = !!anchor && anchor.href === url;
        parent.postMessage({type: 'cave:page-link', url, newTab}, '*');
    }
    function enter() {
        if (nonce && navigator.userActivation.isActive) parent.postMessage({type: 'cave:post-entry', nonce, path}, appOrigin);
    }
    window.cave = {...window.cave, data, posts, open, openLink, enter, getLanguage};
})();
