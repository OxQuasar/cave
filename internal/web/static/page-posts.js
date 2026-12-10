const dialog = document.getElementById("cave-post-dialog");
const find = selector => dialog.querySelector(selector);
const form = find("[data-post-form]");
const deletion = find("[data-post-delete]");
const extra = find("[data-post-fields]");
const status = find("[data-post-status]");
const loading = find("[data-post-loading]");
const destination = find("[data-post-destination]");
const signIn = find("[data-post-signin]");
const enter = find("[data-post-enter]");
const close = find('form[method="dialog"] button');
const postID = /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/;
let active;

function showError(response, text) {
    signIn.hidden = response?.status !== 401;
    enter.hidden = response?.status !== 403;
    status.textContent = text || (response?.status === 401 ? dialog.dataset.signedOut :
        response?.status === 403 ? dialog.dataset.unapproved : dialog.dataset.error);
    status.hidden = false;
}

function finish(result) {
    active?.port.postMessage(result);
    active?.port.close();
    active = undefined;
    if (dialog.open) dialog.close();
}

dialog.addEventListener("close", () => { if (!dialog.open && active) finish({status: "cancelled"}); });
dialog.addEventListener("cancel", event => { if (active?.saving) event.preventDefault(); });

window.addEventListener("message", async event => {
    const request = event.data;
    const deleting = request?.type === "cave:delete-post";
    if ((!deleting && request?.type !== "cave:compose-post") || event.origin !== "null" || event.ports.length !== 1) return;
    const [port] = event.ports;
    const answer = (message) => { port.postMessage(message); port.close(); };
    const frame = Array.from(document.querySelectorAll("iframe[data-post-page][src]"))
        .find(node => !node.hidden && node.contentWindow === event.source);
    const url = frame && new URL(frame.src);
    const nonce = url && /^#cave-storage=([a-f0-9]{32})$/.exec(url.hash)?.[1];
    if (!nonce || request.nonce !== nonce || request.path !== url.pathname ||
        typeof request.board !== "string" || !/^[a-z][a-z0-9-]{0,31}$/.test(request.board) ||
        (deleting ? typeof request.id !== "string" || !postID.test(request.id) :
            typeof request.payload !== "string" || request.payload.length > 40 * 1024) || !navigator.userActivation.isActive) {
        answer({error: dialog.dataset.error});
        return;
    }
    if (dialog.open || document.getElementById("cave-external-app")?.open) {
        answer({status: "cancelled"});
        return;
    }
    let content;
    if (!deleting) {
        try { content = JSON.parse(request.payload); }
        catch { answer({error: dialog.dataset.error}); return; }
    }
    const endpoint = `/api/pages/${frame.dataset.postPage}/posts/${request.board}`;
    const state = {port, deleting, endpoint: deleting ? `${endpoint}/${request.id}/delete` : endpoint};
    active = state;
    form.reset();
    extra.replaceChildren();
    form.hidden = deletion.hidden = destination.hidden = status.hidden = signIn.hidden = enter.hidden = true;
    loading.hidden = false;
    find('#cave-post-title').textContent = deleting ? dialog.dataset.deleteTitle : dialog.dataset.publishTitle;
    dialog.showModal();
    port.postMessage({status: "opened"});
    try {
        const response = await fetch(state.endpoint, {redirect: "error", signal: AbortSignal.timeout(10000)});
        if (active !== state || !dialog.open) return;
        const board = await response.json().catch(() => ({}));
        if (active !== state || !dialog.open) return;
        if (!response.ok) {
            showError(response, board.error || (response.status === 404 ? dialog.dataset.missing : undefined));
            return;
        }
        if (deleting) {
            find('[data-delete-summary]').textContent = board.summary;
            find('[data-delete-page]').textContent = board.page;
            deletion.hidden = false;
            return;
        }
        state.revision = board.revision;
        state.fields = board.fields || [];
        find("[data-post-board]").textContent = board.label;
        find("[data-post-page-title]").textContent = board.page;
        destination.hidden = false;
        const title = form.elements.namedItem("title"), body = form.elements.namedItem("body");
        title.required = !!board.titleRequired;
        title.maxLength = request.board === "projects" ? 100 : 120;
        body.maxLength = request.board === "projects" ? 1000 : 2500;
        title.value = typeof content?.title === "string" ? content.title : "";
        body.value = typeof content?.body === "string" ? content.body : "";
        for (const field of state.fields) {
            const label = document.createElement("label");
            label.textContent = field.label;
            const input = document.createElement(request.board === "projects" && field.key === "contact" ? "input" : "textarea");
            if (input.tagName === "TEXTAREA") input.rows = 2;
            input.maxLength = input.tagName === "INPUT" ? 2048 : 500;
            input.name = "field-" + field.key;
            input.required = !!field.required;
            if (typeof content?.fields?.[field.key] === "string") input.value = content.fields[field.key];
            label.append(input);
            extra.append(label);
        }
        form.hidden = false;
    } catch {
        if (active === state && dialog.open) showError();
    } finally {
        if (active === state) loading.hidden = true;
    }
});

async function submit(event) {
    event.preventDefault();
    const state = active;
    const current = event.currentTarget;
    if (!state || state.saving || !dialog.open || current.hidden || !event.isTrusted ||
        state.deleting !== (current === deletion)) return;
    const payload = state.deleting ? {confirm: true} : {
        revision: state.revision,
        title: form.elements.namedItem("title").value,
        body: form.elements.namedItem("body").value,
        fields: Object.fromEntries(state.fields.map(({key}) => [key, form.elements.namedItem("field-" + key).value])),
    };
    const button = current.querySelector('button[type="submit"]');
    button.disabled = close.disabled = state.saving = true;
    status.hidden = true;
    try {
        const response = await fetch(state.endpoint, {method: "POST", redirect: "error",
            headers: {"Content-Type": "application/json"}, body: JSON.stringify(payload)});
        if (!response.ok) {
            const result = await response.json().catch(() => ({}));
            showError(response, result.error);
            return;
        }
        finish(await response.json());
    } catch {
        // Do not retry automatically: the request may have reached Cave.
        showError();
    } finally {
        close.disabled = button.disabled = state.saving = false;
    }
}
form.addEventListener("submit", submit);
deletion.addEventListener("submit", submit);
