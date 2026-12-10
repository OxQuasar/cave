const form = document.querySelector('[data-rebase-form]');
const status = form.querySelector('[data-rebase-status]');
const save = form.querySelector('[value="apply"]');
const result = document.querySelector('[data-merge-result]');
const resultFrame = result.querySelector('iframe');
let previewing = false, choiceVersion = 0;

function params(action) {
    const body = new URLSearchParams({action});
    for (const key of ['base_id', 'head_id', 'live_id', 'thread_id']) body.set(key, form.elements[key].value);
    return body;
}
async function request(body) {
    const response = await fetch(form.getAttribute('action'), {
        method: 'POST', mode: 'same-origin', redirect: 'error',
        headers: {'Accept': 'application/json', 'X-Cave-AI-Selection': form.dataset.aiSelection}, body,
    });
    if (response.ok) return response.json();
    const plain = response.headers.get('Content-Type')?.startsWith('text/plain');
    throw new Error(plain ? (await response.text()).trim() || form.dataset.error
        : response.status === 409 ? form.dataset.changed : form.dataset.error);
}
function choiceChanged() {
    choiceVersion++;
    if (!form.querySelector('[value="preview"]')) return;
    if (!result.hidden) status.textContent = form.dataset.updated;
    result.hidden = true;
    resultFrame.removeAttribute('src');
    form.elements.receipt.value = '';
    save.disabled = true;
}
form.addEventListener('change', choiceChanged);
form.addEventListener('submit', async event => {
    if (event.submitter?.value !== 'preview') return;
    event.preventDefault();
    if (previewing) return;
    previewing = true;
    const version = choiceVersion;
    const body = new URLSearchParams(new FormData(form));
    body.set('action', 'preview');
    const button = event.submitter;
    button.disabled = true;
    save.disabled = true;
    status.textContent = '…';
    try {
        const {url, receipt} = await request(body);
        if (!url || !receipt) throw new Error(form.dataset.error);
        const available = await fetch(url, {method: 'HEAD', credentials: 'omit', redirect: 'error', signal: AbortSignal.timeout(12000)});
        if (!available.ok) throw new Error(form.dataset.error);
        if (version !== choiceVersion) {
            status.textContent = form.dataset.updated;
            return;
        }
        const loaded = new Promise(resolve => resultFrame.addEventListener('load', resolve, {once: true}));
        resultFrame.src = url;
        result.hidden = false;
        result.scrollIntoView({block:'start'});
        if (!await Promise.race([loaded.then(() => true), new Promise(resolve => setTimeout(() => resolve(false), 12000))])) {
            throw new Error(form.dataset.error);
        }
        if (version !== choiceVersion) return;
        form.elements.receipt.value = receipt;
        status.textContent = '';
        save.disabled = false;
    } catch (err) { status.textContent = err.message; }
    finally { button.disabled = false; previewing = false; }
});
form.querySelector('[data-refresh-frames]')?.addEventListener('click', async event => {
    const button = event.currentTarget;
    button.disabled = true;
    status.textContent = '…';
    try {
        const urls = await request(params('frames'));
        const frames = document.querySelectorAll('.merge-sources iframe');
        frames[0].src = urls.draft;
        frames[1].src = urls.live;
        status.textContent = '';
    } catch (err) { status.textContent = err.message; }
    finally { button.disabled = false; }
});

const chat = document.querySelector('[data-merge-chat]');
if (chat) {
    const compose = chat.querySelector('[data-merge-chat-form]');
    const input = compose.elements.prompt;
    const log = chat.querySelector('[data-merge-transcript]');
    const note = chat.querySelector('[data-merge-chat-status]');
    const use = chat.querySelector('[data-use-suggestion]');
    const sessions = new Map();
    let current, busy = false;
    let availability = 0;

    function mode() {
        return chat.dataset.mode === 'chat' && current?.large ? 'large' : chat.dataset.mode;
    }
    function render() {
        const state = mode();
        const ready = state === 'chat';
        for (const element of chat.querySelectorAll('[data-merge-message]')) {
            element.hidden = element.dataset.mergeMessage !== state;
        }
        compose.hidden = log.hidden = chat.querySelector('[data-merge-provider-note]').hidden = !ready;
        chat.querySelector('[data-chat-path]').textContent = current.field.dataset.path;
        log.replaceChildren();
        for (const m of [{role:'assistant', content:chat.dataset.ready}, ...current.messages]) {
            const entry = document.createElement('article');
            entry.className = 'message';
            const name = document.createElement('strong');
            name.textContent = m.role === 'user' ? chat.dataset.you : chat.dataset.assistant;
            const text = document.createElement('p');
            text.className = 'plain';
            text.textContent = m.content;
            entry.append(name, text);
            log.append(entry);
        }
        log.scrollTop = log.scrollHeight;
        use.hidden = typeof current.suggestion !== 'string';
    }
    async function checkAvailability() {
        const check = ++availability;
        try {
            const state = await request(params('chat-status'));
            if (check !== availability) return;
            const wasBlocked = mode() !== 'chat';
            chat.dataset.mode = state.mode;
            form.dataset.aiSelection = state.selection;
            render();
            if (wasBlocked && mode() === 'chat' && chat.open) input.focus();
        } catch (err) {
            if (check === availability && chat.open) note.textContent = err.message;
        }
    }
    window.addEventListener('focus', () => {
        if (chat.open && !busy) void checkAvailability();
    });
    for (const button of form.querySelectorAll('[data-merge-ai]')) button.addEventListener('click', () => {
        const field = button.closest('[data-merge-file]');
        if (!sessions.has(field)) sessions.set(field, {field, messages: [], large: button.hasAttribute('data-merge-large')});
        if (current?.field !== field) input.value = '';
        current = sessions.get(field);
        chat.hidden = false;
        chat.open = true;
        note.textContent = '';
        render();
        if (mode() === 'chat') input.focus();
        else chat.querySelector('summary').focus();
        void checkAvailability();
    });
    use.addEventListener('click', () => {
        if (typeof current?.suggestion !== 'string') return;
        const id = current.field.dataset.mergeFile;
        form.elements[`text-${id}`].value = current.suggestion;
        const label = current.field.querySelector('[data-choice-ai]');
        label.hidden = false;
        label.querySelector('input').checked = true;
        choiceChanged();
        note.textContent = chat.dataset.suggestion;
        chat.open = false;
        current.field.querySelector('[data-merge-ai]').focus();
    });
    const example = chat.querySelector('[data-merge-example]');
    example.addEventListener('click', () => {
        input.value = chat.dataset.example;
        compose.requestSubmit();
    });
    input.addEventListener('keydown', event => {
        if (event.key !== 'Enter' || event.shiftKey || event.isComposing) return;
        event.preventDefault();
        if (!busy) compose.requestSubmit();
    });
    compose.addEventListener('submit', async event => {
        event.preventDefault();
        const prompt = input.value.trim();
        if (!prompt || busy || !current || mode() !== 'chat') return;
        // Send using the selection displayed when this turn began.
        availability++;
        const session = current;
        const file = session.field.dataset.mergeFile;
        const body = params('suggest');
        body.set('file', file);
        body.set('prompt', prompt);
        const history = session.messages.slice(-12);
        while (history.length && new TextEncoder().encode(JSON.stringify(history)).length > 64 * 1024) history.splice(0, 2);
        body.set('history', JSON.stringify(history));
        if (typeof session.suggestion === 'string') body.set('working', session.suggestion);
        else if (form.elements[`choice-${file}`].value === 'edit') body.set('working', form.elements[`text-${file}`].value);
        busy = true;
        const controls = [...form.querySelectorAll('[data-merge-ai]'), ...compose.querySelectorAll('button')];
        for (const control of controls) control.disabled = true;
        note.textContent = chat.dataset.wait;
        input.readOnly = true;
        session.messages.push({role:'user', content:prompt});
        render();
        try {
            const answer = await request(body);
            if (typeof answer.reply !== 'string') throw new Error(form.dataset.error);
            if (answer.thread_id) form.elements.thread_id.value = answer.thread_id;
            session.messages.push({role:'assistant', content:answer.reply});
            if (typeof answer.text === 'string') session.suggestion = answer.text;
            input.value = '';
            render();
            note.textContent = '';
        } catch (err) {
            session.messages.pop();
            render();
            note.textContent = err.message;
        } finally {
            busy = input.readOnly = false;
            for (const control of controls) control.disabled = false;
            if (chat.open) input.focus();
        }
    });
}
