const dialog = document.getElementById('cave-post-dialog');
const find = selector => dialog.querySelector(selector);
const name = /^[a-z][a-z0-9-]{0,31}$/;
const uuid = /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/;
const actions = new Set(['publish', 'edit', 'delete', 'hide']);
const form = find('[data-confirm-form]');
const button = find('[data-confirm]');
const close = find('[data-close]');
let active;

function sourceFrame(event) {
    if (event.origin !== 'null') return null;
    const frame = [...document.querySelectorAll('iframe[data-post-page][src]')]
        .find(node => !node.hidden && node.contentWindow === event.source);
    if (!frame) return null;
    const url = new URL(frame.src);
    const nonce = /^#cave-storage=([a-f0-9]{32})$/.exec(url.hash)?.[1];
    return nonce && event.data.nonce === nonce && event.data.path === url.pathname ? {frame, url} : null;
}

async function api(url, body) {
    const options = {redirect: 'error', signal: AbortSignal.timeout(10000)};
    if (body !== undefined) Object.assign(options, {method: 'POST', headers: {'Content-Type': 'application/json'}, body});
    const response = await fetch(url, options);
    if (response.ok) return response.json();
    const result = await response.json().catch(() => ({}));
    throw Object.assign(new Error(result.error || (response.status === 401 ? dialog.dataset.signin : dialog.dataset.error)),
        {status: response.status, fields: result.fields});
}

function reply(port, value) {
    port.postMessage(value);
    port.close();
}
function failure(err) {
    return {error: err.status ? err.message : dialog.dataset.error, fields: err.fields, status: err.status};
}
function finish(result) {
    if (active) reply(active.port, result);
    active = undefined;
    if (dialog.open) dialog.close();
}
dialog.addEventListener('close', () => { if (!dialog.open && active) finish({status: 'cancelled'}); });
dialog.addEventListener('cancel', event => { if (active?.saving) event.preventDefault(); });

window.addEventListener('message', async event => {
    const request = event.data;
    if (request?.type === 'cave:post-entry') {
        if (sourceFrame(event) && navigator.userActivation.isActive && dialog.dataset.entry) location.assign(dialog.dataset.entry);
        return;
    }
    if (request?.type !== 'cave:posts' || event.ports.length !== 1) return;
    const [port] = event.ports;
    const source = sourceFrame(event);
    if (!source || typeof request.board !== 'string' || !name.test(request.board)) {
        reply(port, {error: dialog.dataset.error});
        return;
    }
    const {frame, url} = source;
    const draft = frame.hasAttribute('data-draft-frame');
    const revision = draft ? url.pathname.split('/')[2]?.split('.')[1] : url.pathname.split('/')[3];
    if (!uuid.test(revision || '')) { reply(port, {error: dialog.dataset.error}); return; }
    const endpoint = `/api/pages/${frame.dataset.postPage}/posts/${request.board}/`;
    if (request.op === 'access') {
        const ids = request.data;
        if (!Array.isArray(ids) || ids.length > 50 || ids.some(id => typeof id !== 'string' || !uuid.test(id))) {
            reply(port, {error: dialog.dataset.error});
            return;
        }
        try { reply(port, await api(endpoint + 'access?' + new URLSearchParams({ids: ids.join(','), draft: draft ? revision : ''}))); }
        catch (err) { reply(port, failure(err)); }
        return;
    }
    if (request.op !== 'action' || typeof request.data !== 'string' || request.data.length > 48 * 1024 || !navigator.userActivation.isActive) {
        reply(port, {error: dialog.dataset.error});
        return;
    }
    let input;
    try { input = JSON.parse(request.data); } catch { reply(port, {error: dialog.dataset.error}); return; }
    if (!input || !actions.has(input.action) || Object.hasOwn(input, 'revision')) { reply(port, {error: dialog.dataset.error}); return; }
    if (active || dialog.open || document.getElementById('cave-external-app')?.open) {
        reply(port, {status: 'cancelled'});
        return;
    }
    const state = {port, endpoint, frame, src: frame.src};
    active = state;
    port.postMessage({waiting: true});
    try {
        if (draft) {
            finish(await api(endpoint + 'simulate', JSON.stringify({...input, revision})));
            return;
        }
        const result = await api(endpoint + 'prepare', JSON.stringify({...input, revision}));
        if (frame.src !== state.src) { finish({status: 'cancelled'}); return; }
        state.payload = JSON.stringify(result.payload);
        find('[data-title]').textContent = button.dataset[input.action];
        find('[data-destination]').textContent = `${result.page} · ${result.board}`;
        const target = result.target;
        find('[data-target]').textContent = target ? [target.title, `${target.alias} · ${target.createdAt.slice(0, 19).replace('T', ' ')} UTC`,
            ...(input.action === 'edit' ? [] : [target.body])].filter(Boolean).join('\n') : '';
        const list = find('[data-summary]');
        list.replaceChildren();
        const content = result.payload.content;
        if (input.action === 'publish' || input.action === 'edit') {
            for (const [label, value] of [[dialog.dataset.titleLabel, content.title], [dialog.dataset.bodyLabel, content.body],
                ...(result.fields || []).map(f => [f.label, content.fields?.[f.key]])]) {
                if (!value) continue;
                const dt = document.createElement('dt'), dd = document.createElement('dd');
                dt.textContent = label;
                dd.textContent = value;
                list.append(dt, dd);
            }
        }
        button.textContent = button.dataset[input.action];
        button.classList.toggle('danger', input.action === 'delete' || input.action === 'hide');
        dialog.showModal();
    } catch (err) { finish(failure(err)); }
});

form.addEventListener('submit', async event => {
    event.preventDefault();
    const state = active;
    if (!event.isTrusted || !dialog.open || !state?.payload || state.saving) return;
    if (state.frame.src !== state.src) { finish({status: 'cancelled'}); return; }
    button.disabled = close.disabled = state.saving = true;
    try { finish(await api(state.endpoint + 'commit', state.payload)); }
    catch (err) { finish(failure(err)); }
    finally { button.disabled = close.disabled = false; }
});
