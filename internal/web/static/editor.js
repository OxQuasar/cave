function uiText(english, chinese) {
    return document.documentElement.lang.startsWith("zh") ? chinese : english;
}

// These messages arrive as plain-text precondition failures or streamed chat errors.
const chatErrorsZh = new Map([
    ["No AI credential is connected. Add an API key or Codex access token in AI settings.", "尚未连接 AI 凭据。请在 AI 设置中添加 API 密钥或 Codex 访问令牌。"],
    ["Your AI provider changed. Reload the page and check AI settings before sending again.", "AI 服务已变更。请重新载入页面，检查 AI 设置后再发送。"],
    ["Your Codex access token expired. Replace or remove it in AI settings.", "Codex 访问令牌已过期。请在 AI 设置中更换或移除令牌。"],
    ["You’ve used this week’s shared account tokens. Ask a root admin to raise your cap, or add your own credential in AI settings.", "你本周的共享账户 token 已用完。请联系站点管理员提高上限，或在 AI 设置中添加自己的凭据。"],
    ["A run is active or the draft changed. Reload the editor and try again.", "已有任务正在运行，或草稿已变更。请重新载入编辑器后再试。"],
    ["The run timed out. Any saved changes are still in your draft.", "任务已超时。已保存的修改仍保留在草稿中。"],
    ["Chat could not finish. Any saved changes are still in your draft.", "对话意外中断。已保存的修改仍保留在草稿中。"],
    ["Could not compact this chat. Your transcript and previous context are unchanged.", "无法压缩此对话。聊天记录和原有上下文均未改变。"],
    ["Send /fullcompact without search or a screenshot.", "请勿在发送 /fullcompact 时附带搜索或截图。"],
    ["Your saved AI credential could not be read. Replace or remove it in AI settings.", "无法读取已保存的 AI 凭据。请在 AI 设置中更换或移除。"],
    ["Your AI credential changed or expired. Reload and check AI settings on your homepage.", "AI 凭据已变更或过期。请重新载入页面并检查主页的 AI 设置。"],
    ["The AI provider rejected your API key or token. Check AI settings on your homepage.", "AI 服务拒绝了当前 API 密钥或令牌。请检查主页的 AI 设置。"],
    ["The AI provider rejected the request. Check your plan or API usage limits before trying again.", "AI 服务拒绝了请求。请检查套餐或 API 用量限制后再试。"],
    ["The AI provider did not grant access to the model. Check your plan or API project permissions.", "AI 服务未授权访问此模型。请检查套餐或 API 项目权限。"],
    ["Enter short public search keywords, not a URL.", "请输入简短的公开搜索关键词，而不是网址。"],
    ["Enter a valid prompt of up to 4000 characters.", "请输入不超过 4000 字的有效消息。"],
    ["Public web search is not configured on this Cave server.", "此 Cave 服务器尚未配置公开网页搜索。"],
    ["The AI did not run your requested web search.", "AI 未执行你请求的网页搜索。"],
]);

const toolLabels = {
    list: ["List draft files", "列出草稿文件"],
    read: ["Read file", "读取文件"],
    search_draft: ["Search draft", "搜索草稿", "matches", "处匹配"],
    check_preview: ["Check preview", "检查预览", "issues", "个问题"],
    inspect_page: ["Inspect full community page", "检查完整社区页面"],
    search_images: ["Search images", "搜索图片", "results", "条结果"],
    web_search: ["Search web", "搜索网页", "sources", "个来源"],
    apply: ["Edit draft", "编辑草稿"],
};

function isWebSource(source) {
    try {
        const url = new URL(source.url);
        return url.protocol === "https:" && !url.username && !url.password && typeof source.title === "string";
    } catch { return false; }
}

// The fetch response uses SSE framing, but EventSource cannot send POST bodies.
async function* readEvents(body) {
    const reader = body.pipeThrough(new TextDecoderStream()).getReader();
    let buffer = "", event = "";
    let data = [], dataSize = 0;
    const limit = 1 << 20;
    try {
        while (true) {
            const { value, done } = await reader.read();
            if (done && !buffer.endsWith("\r")) return;
            buffer += done ? "\n" : value; // Resolve a final standalone CR.
            let start = 0;
            while (true) {
                const end = buffer.slice(start).search(/[\r\n]/);
                if (end === -1) break;
                const stop = start + end;
                // A CR at a chunk boundary might be the first half of a CRLF.
                if (buffer[stop] === "\r" && stop === buffer.length - 1) break;
                if (end > limit) throw new Error(uiText("Chat response exceeded the stream limit.", "对话回复超过了大小限制。"));
                const line = buffer.slice(start, stop);
                start = stop + (buffer[stop] === "\r" && buffer[stop + 1] === "\n" ? 2 : 1);
                if (!line) {
                    if (data.length) yield [event, data.join("\n")];
                    event = "";
                    data = [];
                    dataSize = 0;
                } else {
                    const colon = line.indexOf(":");
                    const name = colon === -1 ? line : line.slice(0, colon);
                    let value = colon === -1 ? "" : line.slice(colon + 1);
                    if (value[0] === " ") value = value.slice(1);
                    if (name === "event") event = value;
                    if (name === "data") {
                        dataSize += value.length + 1;
                        if (dataSize > limit) throw new Error(uiText("Chat response exceeded the stream limit.", "对话回复超过了大小限制。"));
                        data.push(value);
                    }
                }
            }
            buffer = buffer.slice(start);
            if (buffer.length > limit) throw new Error(uiText("Chat response exceeded the stream limit.", "对话回复超过了大小限制。"));
        }
    } finally {
        await reader.cancel().catch(() => {});
        reader.releaseLock();
    }
}

const revisionID = /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/;

function tokenCount(n) {
    return n >= 1e6 ? (n / 1e6).toFixed(1) + "M" : (n / 1e3).toFixed(1) + "K";
}

// A count from the server; anything else reads as zero.
function count(value) {
    const n = Number(value);
    return Number.isSafeInteger(n) && n >= 0 ? n : 0;
}

async function screenshotAttachment(file) {
    if (!file) return undefined;
    if (!['image/png', 'image/jpeg'].includes(file.type) || file.size > 384 * 1024) {
        throw new Error(uiText("Attach a PNG or JPEG screenshot up to 384 KiB. Crop or resize it if needed.", "请附上不超过 384 KiB 的 PNG 或 JPEG 截图，必要时请裁剪或缩小。"));
    }
    return await new Promise((resolve, reject) => {
        const reader = new FileReader();
        reader.onload = () => resolve(String(reader.result).split(',')[1]);
        reader.onerror = () => reject(new Error(uiText("Could not read the screenshot.", "无法读取截图。")));
        reader.readAsDataURL(file);
    });
}

function updateCommunityLayout(host, layout, canvasURL) {
    if (!host || !Array.isArray(layout?.sections)) return;
    const parts = Array.from(host.querySelectorAll(":scope > [data-page-part]"));
    const byName = new Map(parts.map(part => [part.dataset.pagePart, part]));
    if (layout.sections.length !== parts.length || new Set(layout.sections).size !== parts.length ||
        !layout.sections.every(name => byName.has(name))) return;
    if (!layout.sections.every((name, i) => name === parts[i].dataset.pagePart)) {
        // Move the surrounding sections, not the iframe's ancestor: moving
        // that node would reset the sandbox even on a layout-only edit.
        const canvas = byName.get("canvas");
        const split = layout.sections.indexOf("canvas");
        for (const name of layout.sections.slice(0, split)) host.insertBefore(byName.get(name), canvas);
        for (const name of layout.sections.slice(split + 1)) host.append(byName.get(name));
    }
    for (const [name, part] of byName) part.dataset.surface = layout.surfaces?.[name] || "";
    host.dataset.spacing = layout.spacing;
    host.dataset.position = layout.position;
    const image = host.querySelector("[data-community-background]");
    let src = null;
    if (typeof layout.background === "string" && layout.background) {
        try {
            const local = /^images\/[A-Z2-7]{26}\.(png|jpg|gif)$/.test(layout.background);
            const url = local ? new URL(layout.background, canvasURL) : new URL(layout.background);
            if ((local || url.protocol === "https:") && !url.username && !url.password) src = url.href;
        } catch { /* Leave the background hidden if there is no valid URL. */ }
    }
    host.toggleAttribute("data-has-background", src !== null);
    image.hidden = src === null;
    if (src === null) image.removeAttribute("src");
    else if (image.src !== src) image.src = src;
}

function editor() {
    let frame, communityLayout, transcript, agentStream, agentCursor, agentEvents, agentOrigin, agentPath, agentBoard, publishedPreview, publishedRevision;
    let personalPublished, scrollFrame = 0;
    return {
        busy: false, prompt: "", error: "", signInRequired: false, messages: [],
        threadID: "", loadingChat: false, chatError: "",
        pairBusy: false, pairCode: "", pairStatus: "", agentStatus: "", agentConnection: "",
        base: "", head: "", stale: false, previewOrigin: "", previewURL: null,
        usage: null, activity: "", activityPending: false, sources: [], canUndo: false,
        init() {
            const state = this.$el.dataset;
            this.threadID = state.thread || "";
            const panel = this.$el.querySelector("[data-chat-panel]");
            this.readChatPanel(panel);
            frame = this.$el.querySelector("[data-draft-frame]");
            communityLayout = this.$el.querySelector("[data-community-layout]");
            panel?.closest(".chat-dock").addEventListener("toggle", () => this.scrollTranscript());
            this.base = state.base;
            this.head = state.head;
            this.stale = state.stale === "true";
            this.canUndo = state.canUndo === "true";
            this.previewOrigin = state.previewOrigin;
            this.previewURL = frame?.getAttribute("src") || null;
            publishedPreview = state.publishedPreview;
            publishedRevision = state.publishedRevision;
            personalPublished = state.personalPublished;
            agentCursor = state.agentCursor;
            agentEvents = state.agentEvents;
            agentOrigin = state.agentOrigin;
            agentPath = state.agentPath;
            agentBoard = state.agentBoard;
            this.agentConnection = state.agentConnection || "";
            this.scrollTranscript();
            this.watchAgent();
        },
        readChatPanel(panel) {
            const [calls, input, cached, output, threadInput, threadOutput] = (panel?.dataset.usage || "").split(" ").map(count);
            this.usage = calls ? { input, cached, output, threadInput, threadOutput } : null;
            transcript = panel?.querySelector("[data-chat-transcript]");
        },
        get chatLocked() { return this.busy || this.loadingChat; },
        openChat(event) {
            const link = event.target.closest("[data-chat-open]");
            if (!link || event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
            event.preventDefault();
            if (!link.hasAttribute("aria-current")) return this.loadChat(link.dataset.chatOpen, "GET", true);
        },
        chatAction(event) {
            const form = event.target;
            if (!form.matches("[data-new-chat], [data-delete-chat]")) return;
            event.preventDefault();
            if (this.chatLocked || (form.dataset.deleteChat && !window.confirm(form.dataset.deleteChat))) return;
            return this.loadChat(form.action, "POST", form.hasAttribute("data-new-chat"));
        },
        async loadChat(path, method, focusComposer) {
            if (this.chatLocked) return;
            this.loadingChat = true;
            this.chatError = "";
            const oldPanel = this.$root.querySelector("[data-chat-panel]");
            try {
                const response = await fetch(path, {
                    method, mode: "same-origin", redirect: "error",
                    headers: { "X-Cave-Chat-Panel": "1" },
                });
                if (response.status === 401 || response.status === 403) {
                    this.chatError = uiText("Sign in to Cave to manage chats.", "请登录 Cave 后管理对话。");
                    return;
                }
                if (response.status === 409) {
                    this.chatError = uiText("This chat is still running. Try again once it finishes.", "此对话仍在运行，请等待结束后重试。");
                    return;
                }
                if (!response.ok) throw new Error("Chat request failed");
                const fragment = document.createElement("template");
                fragment.innerHTML = (await response.text()).trim();
                const panel = fragment.content.firstElementChild;
                if (fragment.content.children.length !== 1 || !panel?.matches("[data-chat-panel]") ||
                    panel.dataset.chatUser !== oldPanel.dataset.chatUser) throw new Error("Invalid chat panel");
                const destination = new URL(panel.dataset.chatUrl, location.origin);
                if (destination.origin !== location.origin) throw new Error("Invalid chat destination");
                const { thread } = panel.dataset;
                const historyPanel = panel.querySelector("[data-chat-history]");
                if (historyPanel) historyPanel.open = oldPanel.querySelector("[data-chat-history]")?.open || false;
                if (this.threadID !== thread) this.prompt = "";
                this.threadID = thread;
                this.messages = [];
                this.error = "";
                this.signInRequired = false;
                this.activity = "";
                this.activityPending = false;
                this.sources = [];
                this.readChatPanel(panel);
                window.Alpine.mutateDom(() => {
                    window.Alpine.destroyTree(oldPanel);
                    oldPanel.replaceWith(panel);
                    window.Alpine.initTree(panel);
                });
                this.syncChatLinks(destination);
                this.scrollTranscript();
                await this.$nextTick(); // The composer starts cloaked until Alpine initializes it.
                if (focusComposer) panel.querySelector(".chat-compose textarea")?.focus({ preventScroll: true });
                else if (method === "POST") (historyPanel?.querySelector("[aria-current]") || panel.querySelector("[data-new-chat] button"))?.focus({ preventScroll: true });
            } catch {
                this.chatError = uiText("Could not update chat. Reload the page to see the current history.", "无法更新对话，请刷新页面查看最新记录。");
            } finally {
                this.loadingChat = false;
            }
        },
        syncChatLinks(destination) {
            // Keep the selected chat on refresh, language changes and board form redirects.
            const page = new URL(location.href);
            const current = destination.searchParams.get("thread");
            const follow = url => {
                url.pathname = destination.pathname;
                if (current) url.searchParams.set("thread", current);
                else url.searchParams.delete("thread");
                return url;
            };
            for (const link of document.querySelectorAll(".language-switch a")) {
                link.href = follow(new URL(link.href)).href;
            }
            for (const el of this.$root.querySelectorAll("[data-chat-return]")) {
                const attr = el.matches("form") ? "action" : "href";
                const url = new URL(el.getAttribute(attr), page);
                if (this.threadID) url.searchParams.set("thread", this.threadID);
                else url.searchParams.delete("thread");
                el.setAttribute(attr, url.pathname + url.search);
            }
            history.replaceState(history.state, "", follow(page));
        },
        scrollTranscript() {
            if (!transcript || scrollFrame) return;
            // Run after Alpine has rendered the latest message text.
            scrollFrame = requestAnimationFrame(() => {
                scrollFrame = 0;
                transcript.scrollTop = transcript.scrollHeight;
            });
        },
        sendOnEnter(event) {
            if (event.shiftKey || event.isComposing || event.keyCode === 229) return;
            event.preventDefault();
            const form = event.currentTarget.form;
            const button = form.querySelector("button[type=submit]");
            if (!event.repeat && !this.chatLocked && !button.disabled) form.requestSubmit(button);
        },
        destroy() {
            agentStream?.close();
        },
        watchAgent() {
            if (!agentEvents) return;
            agentStream = new EventSource(agentEvents + "?after=" + encodeURIComponent(agentCursor));
            agentStream.addEventListener("agent", event => {
                if (event.target !== agentStream) return;
                const data = JSON.parse(event.data);
                if (!revisionID.test(data.base_id) || !revisionID.test(data.revision_id)) return;
                agentCursor = event.lastEventId;
                let changed = this.head !== data.revision_id || this.base !== data.base_id;
                if (publishedPreview && revisionID.test(data.published_id) && typeof data.published_url === "string") {
                    changed ||= publishedRevision !== data.published_id;
                    publishedPreview = data.published_url;
                    publishedRevision = data.published_id;
                }
                this.base = data.base_id;
                if (publishedPreview) this.stale = this.base !== publishedRevision;
                if (changed) this.updatePreview(data);
                this.canUndo = data.can_undo === true;
                if (data.kind === "message") this.agentStatus = uiText("Message received. Your local agent is working…", "已收到消息，本地 Agent 正在处理…");
                if (data.kind === "failed") this.agentStatus = uiText("Local agent edit interrupted. Check the agent window for details.", "本地 Agent 的编辑已中断，请到 Agent 窗口查看详情。");
                if (data.kind === "complete") this.agentStatus = uiText("Local agent finished with no page changes.", "本地 Agent 已完成，本次没有页面修改。");
                if (data.kind === "draft_updated") this.agentStatus = uiText("Paired agent updated your draft. Review the changes below.", "已连接的 Agent 更新了草稿，请查看下方修改。");
            });
        },
        get agentInstructions() {
            if (!this.pairCode) return "";
            const target = agentBoard ? uiText(`my private community draft for ${agentOrigin}${agentBoard}`, `我在 ${agentOrigin}${agentBoard} 的私有社区草稿`) : uiText(`my private Cave homepage at ${agentOrigin}`, `我在 ${agentOrigin} 的 Cave 私人主页`);
            return uiText(
                `Pair this chat with ${target}. Read ${agentOrigin}/static/cave-agent.md and use one-time code ${this.pairCode}. Follow the guide for each requested edit. If I haven't requested an edit, just confirm pairing. Keep the code and token out of replies and use them only on this site. I'll review changes in Cave.`,
                `请在当前对话中连接${target}。阅读 ${agentOrigin}/static/cave-agent.md，再使用一次性配对码 ${this.pairCode}。每次收到修改请求时按指南编辑；没有请求时仅确认连接。配对码和令牌仅用于本站，请勿在回复中显示。我会在 Cave 中检查修改。`
            );
        },
        async authorizeAndCopy() {
            if (await this.setPairing("pair")) await this.copyAgentInstructions();
        },
        async copyAgentInstructions() {
            if (!this.pairCode) return;
            try {
                await navigator.clipboard.writeText(this.agentInstructions);
                this.pairStatus = uiText("Copied. Paste the instructions into your agent chat.", "已复制。请将说明粘贴到 Agent 对话中。");
            } catch {
                this.pairStatus = uiText("Copy the instructions above and paste them into your agent chat.", "请复制上方的说明，并粘贴到 Agent 对话中。");
                await this.$nextTick();
                const field = this.$root.querySelector("[data-agent-instructions]");
                field.focus();
                field.select();
            }
        },
        pairAgent() { return this.setPairing("pair"); },
        disconnectAgent() { return this.setPairing("disconnect"); },
        async setPairing(action) {
            if (this.pairBusy) return;
            this.pairBusy = true;
            this.pairCode = "";
            this.pairStatus = "";
            try {
                const response = await fetch(agentPath + "/" + action, { method: "POST", mode: "same-origin", redirect: "error" });
                if (!response.ok) throw new Error("Pairing request failed");
                if (action === "pair") {
                    this.pairCode = (await response.json()).code;
                    this.agentConnection = uiText("Pairing code ready. Reload AI settings after connecting to see the expiry.", "配对码已生成。连接后刷新 AI 设置，可查看到期时间。");
                } else {
                    this.pairStatus = uiText("Local agent disconnected.", "本地 Agent 已断开。");
                    this.agentConnection = uiText("Not connected.", "尚未连接。");
                }
                return true;
            } catch {
                this.pairStatus = uiText("Could not update the connection. Check that you’re signed in and try again.", "无法更新连接。请确认已登录，然后重试。");
                return false;
            } finally {
                this.pairBusy = false;
            }
        },
        // Like the nous status bar: the newest call's context, then chat totals.
        get usageLine() {
            const u = this.usage;
            if (!u) return "";
            const [i, c, o, ti, to] = [u.input, u.cached, u.output, u.threadInput, u.threadOutput].map(tokenCount);
            return uiText(`${i} in [${c} cached] · ${o} out · chat ${ti} in / ${to} out`,
                `输入 ${i} [缓存 ${c}] · 输出 ${o} · 本对话 输入 ${ti} / 输出 ${to}`);
        },
        get activityLine() {
            return this.activity || (this.busy ? uiText("Thinking…", "思考中…") : uiText("Idle", "空闲"));
        },
        get cannotUndo() { return this.stale || !this.canUndo; },
        get hasSources() { return this.sources.length > 0; },
        toolActivity(data) {
            if (!Object.hasOwn(toolLabels, data.tool)) return;
            const [english, chinese, unit, unitZh] = toolLabels[data.tool];
            const file = typeof data.file === "string" && data.file ? ` · ${data.file}` : "";
            const n = count(data.count);
            let status = uiText(english, chinese) + file;
            this.activityPending = data.state === "start";
            if (this.activityPending) status += "…";
            else if (data.state === "failed") status += uiText(" · failed", " · 失败");
            else if (unit) status += uiText(` · ${n} ${unit}`, ` · ${n} ${unitZh}`);
            this.activity = status;
            if (Array.isArray(data.sources)) this.sources = data.sources.filter(isWebSource);
        },
        get hasDraftChanges() { return this.base !== this.head; },
        get noDraftChanges() { return !this.hasDraftChanges; },
        get showPrivateDraft() { return this.hasDraftChanges && this.head !== publishedRevision; },
        get showPublishedPage() { return !this.showPrivateDraft; },
        get actionDisabled() { return this.busy || this.stale || !this.hasDraftChanges; },
        get publishDisabled() { return this.busy || this.stale || this.head === personalPublished; },
        get previewAvailable() { return this.previewURL !== null; },
        updatePreview(data) {
            if (typeof data.revision_id !== "string" || !revisionID.test(data.revision_id)) {
                throw new Error(uiText("Chat returned an invalid draft revision. Reload to see the current draft.", "返回的草稿版本无效。请重新载入页面以查看当前草稿。"));
            }
            // The toolbar and hidden form head follow the same revision.
            this.head = data.revision_id;
            if (frame && this.previewOrigin) {
                const nextURL = publishedPreview && this.showPublishedPage ? publishedPreview : data.url;
                let url;
                try { url = new URL(nextURL); } catch { /* Report a bad grant below. */ }
                // The Alpine CSP build does not evaluate directives on iframes.
                if (url && `${url.protocol}//${url.host}` === this.previewOrigin && !url.username && !url.password) {
                    if (frame.src.split("#", 1)[0] !== url.href) {
                        if (frame.hasAttribute("data-storage-base")) frame.dataset.storageBase = this.base;
                        if (frame.dataset.storagePage) {
                            const nonce = crypto.getRandomValues(new Uint8Array(16));
                            url.hash = "cave-storage=" + Array.from(nonce, n => n.toString(16).padStart(2, "0")).join("");
                        }
                        frame.src = url.href;
                    }
                    frame.hidden = false;
                    this.previewURL = url.href;
                } else {
                    // Don't display the previous frame as the new revision, or
                    // stop reading chat when the committed preview is unavailable.
                    frame.hidden = true;
                    frame.removeAttribute("src");
                    this.previewURL = null;
                }
            }
            updateCommunityLayout(communityLayout, data.layout, this.previewURL);
        },
        async send(event) {
            const prompt = this.prompt.trim();
            if (!prompt || this.chatLocked) return;
            const form = event.currentTarget;
            if (form.querySelector("button[type=submit]").disabled) return;
            const search = form.querySelector("details[data-web-search][open]");
            const keywords = search?.querySelector("input");
            const webQuery = keywords?.value.trim();
            this.busy = true;
            this.activity = "";
            this.activityPending = false;
            this.sources = [];
            agentStream?.close();
            agentStream = null;
            this.error = "";
            this.signInRequired = false;
            this.prompt = "";
            const replyIndex = this.messages.length + 1;
            let started = false;
            try {
                const screenshotInput = form.querySelector("[data-chat-screenshot]");
                const screenshot = await screenshotAttachment(screenshotInput?.files[0]);
                const response = await fetch(form.action, {
                    method: "POST", mode: "same-origin", credentials: "same-origin", redirect: "error",
                    headers: {
                        "Content-Type": "application/json", Accept: "text/event-stream",
                        "X-Cave-AI-Selection": form.dataset.aiSelection,
                    },
                    body: JSON.stringify({ prompt, web_query: webQuery || undefined, screenshot }),
                });
                if (response.status === 401) {
                    this.signInRequired = true;
                    throw new Error(uiText("You’re not signed in to Cave. Sign in to send your message.", "请先登录 Cave，再发送消息。"));
                }
                if (response.status === 400 || response.status === 412) {
                    throw new Error((await response.text()).trim() || uiText("Check AI settings before sending again.", "请检查 AI 设置后再发送。"));
                }
                if (response.status === 409) throw new Error(uiText("A chat or draft update is already running. Reload to see the current draft.", "对话或草稿正在更新。请重新载入页面以查看当前草稿。"));
                const contentType = response.headers.get("Content-Type") || "";
                if (!response.ok || !response.body || contentType.split(";")[0].trim() !== "text/event-stream") {
                    throw new Error(uiText("Chat could not start. Try again or reload the editor.", "无法开始对话。请重试或重新载入编辑器。"));
                }
                let compacted = false;
                for await (const [name, json] of readEvents(response.body)) {
                    switch (name) {
                        case "ready": {
                            started = true;
                            if (screenshotInput) screenshotInput.value = "";
                            const searchPanel = form.querySelector("details[data-web-search]");
                            if (searchPanel) {
                                searchPanel.querySelector("input").value = "";
                                searchPanel.open = false;
                            }
                            this.messages.push({ id: replyIndex - 1, role: uiText("You", "你"), text: prompt });
                            this.scrollTranscript();
                            break;
                        }
                        case "compaction": {
                            const { state } = JSON.parse(json);
                            this.activityPending = state === "start";
                            if (state === "start") this.activity = uiText("Compacting chat…", "正在压缩对话…");
                            if (state === "done") this.activity = uiText("Chat compacted", "对话已压缩");
                            if (state === "empty") this.activity = uiText("No new messages to compact", "没有新的消息需要压缩");
                            compacted = state === "done" || state === "empty";
                            break;
                        }
                        case "usage": {
                            const u = JSON.parse(json);
                            const previous = this.usage || { threadInput: 0, threadOutput: 0 };
                            const [input, cached, output] = [u.input, u.cached, u.output].map(count);
                            // Totals are absent if the server couldn't record the call.
                            this.usage = {
                                input, cached, output,
                                threadInput: count(u.thread_input) || previous.threadInput + input,
                                threadOutput: count(u.thread_output) || previous.threadOutput + output,
                            };
                            break;
                        }
                        case "text_delta": {
                            const { text } = JSON.parse(json);
                            if (typeof text === "string" && text) {
                                if (!this.messages[replyIndex]) {
                                    this.messages.push({ id: replyIndex, role: uiText("Assistant", "助手"), text: "" });
                                }
                                this.messages[replyIndex].text += text;
                                this.scrollTranscript();
                            }
                            break;
                        }
                        case "activity":
                            this.toolActivity(JSON.parse(json));
                            this.scrollTranscript();
                            break;
                        case "preview_updated":
                            this.updatePreview(JSON.parse(json));
                            this.canUndo = true;
                            this.activity = uiText("Draft updated", "草稿已更新");
                            this.activityPending = false;
                            break;
                        case "done":
                            if (!this.activity || this.activityPending) this.activity = uiText("Finished", "已完成");
                            if (!(compacted && !started) && !this.messages[replyIndex]) this.error = uiText("The AI finished without a text reply. Check the draft for any changes.", "AI 已完成处理，本次没有文字回复。请查看草稿中的修改。");
                            return;
                        case "error": {
                            const { message } = JSON.parse(json);
                            throw new Error(typeof message === "string" && message ? message : uiText("Chat could not finish.", "对话意外中断。"));
                        }
                    }
                }
                throw new Error(uiText("The chat stream ended early. Reload to see saved messages and edits.", "对话连接已中断。请重新载入页面以查看已保存的消息和修改。"));
            } catch (err) {
                if (!started) this.prompt ||= prompt;
                const message = err instanceof Error ? err.message : uiText("Chat could not finish.", "对话意外中断。");
                const translated = chatErrorsZh.get(message);
                this.error = translated ? uiText(message, translated) : message;
                this.activity = uiText("Stopped", "已停止");
            } finally {
                this.busy = false;
                // Reconcile the final revision and replay any intervening events.
                this.watchAgent();
            }
        },
    };
}

document.addEventListener("click", event => {
    const button = event.target.closest("[data-open-dialog]");
    if (!button) return;
    const dialog = document.getElementById(button.dataset.openDialog);
    if (dialog instanceof HTMLDialogElement && !dialog.open) dialog.showModal();
});
for (const dialog of document.querySelectorAll("dialog[data-auto-open]")) {
    dialog.showModal();
}

document.addEventListener("alpine:init", () => window.Alpine.data("caveEditor", editor), { once: true });
// The official CSP CDN build starts Alpine automatically. Register first.
import("./vendor/alpine-csp-3.17.5.min.js");
