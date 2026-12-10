const dialog = document.getElementById("cave-post-dialog");
const find = selector => dialog.querySelector(selector);
const form = find("[data-post-form]");
const extra = find("[data-post-fields]");
const status = find("[data-post-status]");
const loading = find("[data-post-loading]");
const destination = find("[data-post-destination]");
const signIn = find("[data-post-signin]");
const enter = find("[data-post-enter]");
const publish = form.querySelector("button");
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
    if (request?.type !== "cave:compose-post" || event.origin !== "null" || event.ports.length !== 1) return;
    const [port] = event.ports;
    const answer = (message) => { port.postMessage(message); port.close(); };
    const frame = Array.from(document.querySelectorAll("iframe[data-post-page][src]"))
        .find(node => !node.hidden && node.contentWindow === event.source);
    const url = frame && new URL(frame.src);
    const nonce = url && /^#cave-storage=([a-f0-9]{32})$/.exec(url.hash)?.[1];
    if (!nonce || request.nonce !== nonce || request.path !== url.pathname ||
        typeof request.board !== "string" || !/^[a-z][a-z0-9-]{0,31}$/.test(request.board) ||
        typeof request.payload !== "string" || request.payload.length > 40 * 1024 || !navigator.userActivation.isActive) {
        answer({error: dialog.dataset.error});
        return;
    }
    if (dialog.open || document.getElementById("cave-external-app")?.open) {
        answer({status: "cancelled"});
        return;
    }
    let content;
    try { content = JSON.parse(request.payload); }
    catch { answer({error: dialog.dataset.error}); return; }
    const state = {port, endpoint: `/api/pages/${frame.dataset.postPage}/posts/${request.board}`};
    active = state;
    form.reset();
    extra.replaceChildren();
    form.hidden = destination.hidden = status.hidden = signIn.hidden = enter.hidden = true;
    loading.hidden = false;
    find('form[method="dialog"] button').disabled = false;
    publish.disabled = false;
    dialog.showModal();
    port.postMessage({status: "opened"});
    try {
        const response = await fetch(state.endpoint, {redirect: "error", signal: AbortSignal.timeout(10000)});
        if (active !== state || !dialog.open) return;
        if (!response.ok) {
            showError(response, response.status === 404 ? dialog.dataset.missing : undefined);
            return;
        }
        const board = await response.json();
        if (active !== state || !dialog.open) return;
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

form.addEventListener("submit", async event => {
    event.preventDefault();
    const state = active;
    if (!state?.revision || state.saving || !dialog.open || !event.isTrusted) return;
    const fields = Object.fromEntries(state.fields.map(({key}) => [key, form.elements.namedItem("field-" + key).value]));
    const body = form.elements.namedItem("body").value;
    const title = form.elements.namedItem("title").value;
    const close = find('form[method="dialog"] button');
    publish.disabled = close.disabled = state.saving = true;
    status.hidden = true;
    try {
        const response = await fetch(state.endpoint, {method: "POST", redirect: "error",
            headers: {"Content-Type": "application/json"},
            body: JSON.stringify({revision: state.revision, title, body, fields})});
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
        close.disabled = publish.disabled = state.saving = false;
    }
});
