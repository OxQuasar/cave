const dock = document.querySelector(".chat-dock");
const aiTab = dock.querySelector("[data-dock-ai]");
const dmTab = dock.querySelector("[data-dock-dm]");
const aiPane = dock.querySelector("[data-ai-pane]");
const dmPane = dock.querySelector("[data-dm-pane]");
const unreadCounts = dock.querySelectorAll("[data-dm-count]");
const collapsedNotice = dock.querySelector("[data-dm-collapsed]");
const get = selector => dmPane.querySelector(selector);
const heading = get("#dm-heading");
const inbox = get("[data-dm-inbox]");
const errorLine = get("[data-dm-error]");
const peers = get("[data-dm-peers]");
const empty = get("[data-dm-empty]");
const back = get("[data-dm-back]");
const search = get("[data-dm-search]");
const clear = get("[data-dm-clear]");
const transcript = get("[data-dm-transcript]");
const older = get("[data-dm-older]");
const compose = get("[data-dm-compose]");
const body = compose.elements.body;
const send = compose.querySelector("button");
const t = (en, zh) => document.documentElement.lang.startsWith("zh") ? zh : en;
const peerPattern = /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/;
const path = "/api/messages";
const defaultHeading = heading.textContent;
const drafts = new Map();
let peer = "", oldest = "", newest = "", inboxPeers = [], searchActive = false;
const user = dock.querySelector("[data-message-user]").dataset.messageUser;
const rendered = new Set();
let opened = 0, searchVersion = 0, fetching = 0, polling = false, sending = false, loadingOlder = false, signedOut = false;

async function request(url, form) {
    const response = await fetch(url, {method: form ? "POST" : "GET", body: form,
        headers: {"X-Cave-Message-User": user}, credentials: "same-origin", mode: "same-origin", redirect: "error", cache: "no-store"});
    if (response.status === 401 || response.status === 403) {
        signedOut = true;
        ++opened;
        ++searchVersion;
        drafts.clear();
        body.value = "";
        transcript.replaceChildren();
        peers.replaceChildren();
        heading.textContent = defaultHeading;
        compose.hidden = back.hidden = older.hidden = inbox.hidden = true;
        renderUnreadCount(0);
        const err = new Error(t("Sign in and reload to use Messages.", "请登录并重新载入以使用私信。"));
        showError(err);
        throw err;
    }
    if (signedOut) throw new Error(t("Reload to use Messages.", "请重新载入以使用私信。"));
    if (response.status === 204) return;
    if (response.ok) return response.json();
    const detail = response.headers.get("Content-Type")?.startsWith("text/plain") && response.status < 500
        ? (await response.text()).trim() : "";
    throw new Error(detail || t("Could not load messages. Check that you’re signed in and try again.", "无法加载私信。请确认已登录后重试。"));
}

function showError(err) {
    errorLine.textContent = err?.message || "";
    errorLine.hidden = !err;
}

function renderPeers(list, isSearch) {
    peers.replaceChildren(...list.map(p => {
        const li = document.createElement("li");
        const button = document.createElement("button");
        button.type = "button";
        button.className = "link-button";
        button.textContent = `${p.alias} · ${p.id.slice(0, 8)}`;
        button.title = p.id;
        const profile = document.createElement("a");
        profile.href = `/members/${p.id}`;
        profile.className = "dm-profile";
        profile.target = "_blank";
        profile.rel = "noopener";
        profile.textContent = t("Profile", "资料");
        if (p.unread) {
            const badge = document.createElement("span");
            badge.className = "badge";
            badge.textContent = String(p.unread);
            button.append(badge);
        }
        button.addEventListener("click", () => openConversation(p.id));
        li.append(button, profile);
        return li;
    }));
    empty.textContent = isSearch ? t("No matching members.", "没有找到匹配的成员。") : t("No conversations yet.", "还没有私信。");
    empty.hidden = list.length > 0;
}

function renderUnreadCount(total) {
    const label = total ? `(${total})` : "";
    for (const count of unreadCounts) {
        count.textContent = label;
        count.hidden = !total;
    }
    if (collapsedNotice) collapsedNotice.hidden = !total;
}

async function refreshInbox() {
    const result = await request(path);
    inboxPeers = result.peers;
    renderUnreadCount(result.unread);
    if (!searchActive) renderPeers(inboxPeers, false);
}

function stashDraft() {
    if (!peer) return;
    if (body.value) drafts.set(peer, body.value);
    else drafts.delete(peer);
}

function setTab(messages) {
    if (aiPane) aiPane.hidden = messages;
    dmPane.hidden = !messages;
    aiTab?.setAttribute("aria-pressed", String(!messages));
    dmTab?.setAttribute("aria-pressed", String(messages));
    if (messages) {
        dock.open = true;
        void refresh(true);
    } else {
        const output = aiPane.querySelector("[data-chat-transcript]");
        if (output) output.scrollTop = output.scrollHeight;
    }
}

function renderMessage(message) {
    const item = document.createElement("article");
    item.className = "message";
    item.dataset.messageId = message.id;
    const author = document.createElement("strong");
    author.textContent = message.mine ? t("You", "你") : heading.textContent;
    const time = document.createElement("time");
    time.dateTime = message.sent_at;
    time.textContent = new Date(message.sent_at).toISOString().slice(0, 16).replace("T", " ") + " UTC";
    const text = document.createElement("p");
    text.className = "plain";
    text.textContent = message.body;
    item.append(author, time, text);
    return item;
}

async function loadConversation(active, version, before = "") {
    const ticket = ++fetching;
    const result = await request(`${path}/${active}${before ? "?before=" + encodeURIComponent(before) : ""}`);
    if (version !== opened || ticket !== fetching) return;
    const items = result.messages;
    heading.textContent = `${result.peer.alias} · ${active.slice(0, 8)}`;
    if (!before && newest && items.length && !items.some(m => rendered.has(m.id))) {
        // More than one page arrived while away. Keep a contiguous tail so
        // the older button can retrieve the gap instead of silently skipping it.
        transcript.replaceChildren();
        rendered.clear();
        oldest = newest = "";
    }
    const scrollHeight = transcript.scrollHeight;
    const atBottom = !newest || scrollHeight - transcript.clientHeight - transcript.scrollTop < 48;
    let next = transcript.firstElementChild;
    for (const m of items) {
        if (rendered.has(m.id)) continue;
        while (next && BigInt(next.dataset.messageId) < BigInt(m.id)) next = next.nextElementSibling;
        transcript.insertBefore(renderMessage(m), next);
        rendered.add(m.id);
    }
    if (before || !oldest) {
        oldest = transcript.firstElementChild?.dataset.messageId || "";
        older.hidden = !result.more;
    }
    newest = transcript.lastElementChild?.dataset.messageId || "";
    if (before) transcript.scrollTop += transcript.scrollHeight - scrollHeight;
    else if (atBottom) transcript.scrollTop = transcript.scrollHeight;
    send.disabled = sending;
    const read = new URLSearchParams();
    for (const m of items) if (m.unread) read.append("id", m.id);
    if (read.size && !dmPane.hidden && dock.open && !document.hidden) {
        await request(`${path}/${active}/read`, read);
    }
}

async function openConversation(id) {
    if (!peerPattern.test(id) || sending) return;
    stashDraft();
    peer = id;
    oldest = newest = "";
    const version = ++opened;
    showError(null);
    heading.textContent = defaultHeading;
    transcript.replaceChildren();
    rendered.clear();
    inbox.hidden = true;
    back.hidden = transcript.hidden = compose.hidden = false;
    older.hidden = true;
    send.disabled = true;
    body.value = drafts.get(id) || "";
    try {
        await loadConversation(id, version);
        await refreshInbox();
    } catch (err) { if (version === opened) showError(err); }
}

function showInbox() {
    if (sending) return;
    stashDraft();
    ++opened;
    peer = "";
    heading.textContent = defaultHeading;
    inbox.hidden = false;
    back.hidden = transcript.hidden = compose.hidden = older.hidden = true;
    showError(null);
    void refresh(true);
}

async function refresh(report = false) {
    if (polling || signedOut || document.hidden) return;
    polling = true;
    try {
        if (peer && !dmPane.hidden && dock.open && !loadingOlder && !sending) await loadConversation(peer, opened);
        await refreshInbox();
    } catch (err) { if (report) showError(err); }
    finally { polling = false; }
}

if (aiTab) dock.querySelector(".chat-switch").hidden = false;
else dmPane.hidden = false;
aiTab?.addEventListener("click", () => setTab(false));
dmTab?.addEventListener("click", () => setTab(true));
back.addEventListener("click", showInbox);
search.addEventListener("submit", async event => {
    event.preventDefault();
    const q = search.elements.q.value.trim();
    if (!q) return;
    const version = ++searchVersion;
    showError(null);
    clear.hidden = false;
    try {
        const matches = await request(`${path}/search?${new URLSearchParams({q})}`);
        if (version !== searchVersion) return;
        searchActive = true;
        renderPeers(matches, true);
    } catch (err) { if (version === searchVersion) showError(err); }
});
search.addEventListener("reset", () => {
    ++searchVersion;
    searchActive = false;
    clear.hidden = true;
    showError(null);
    renderPeers(inboxPeers, false);
});
older.addEventListener("click", async () => {
    if (!oldest || loadingOlder || sending) return;
    const version = opened;
    loadingOlder = older.disabled = true;
    try { await loadConversation(peer, version, oldest); }
    catch (err) { if (version === opened) showError(err); }
    finally { loadingOlder = older.disabled = false; }
});
body.addEventListener("keydown", event => {
    if (event.key !== "Enter" || event.shiftKey || event.isComposing || event.keyCode === 229) return;
    event.preventDefault();
    if (!event.repeat && !send.disabled) compose.requestSubmit();
});
compose.addEventListener("submit", async event => {
    event.preventDefault();
    const value = body.value.trim();
    if (!value || !peer || sending || loadingOlder || send.disabled) return;
    sending = send.disabled = back.disabled = true;
    body.readOnly = true;
    showError(null);
    try {
        await request(`${path}/${peer}`, new URLSearchParams({body: value}));
        body.value = "";
        stashDraft();
        await loadConversation(peer, opened);
        transcript.scrollTop = transcript.scrollHeight;
        await refreshInbox();
    } catch (err) { showError(err); }
    finally { sending = send.disabled = back.disabled = body.readOnly = false; }
});

const requested = new URLSearchParams(location.search).get("message");
if (requested && peerPattern.test(requested)) {
    setTab(true);
    void openConversation(requested);
} else void refresh();
setInterval(refresh, 10000);
document.addEventListener("visibilitychange", () => { if (!document.hidden) void refresh(); });
dock.addEventListener("toggle", () => { if (dock.open && !dmPane.hidden) void refresh(); });
