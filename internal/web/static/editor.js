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
async function* readEvents(body, onChunk) {
    const reader = body.pipeThrough(new TextDecoderStream()).getReader();
    let buffer = "", event = "", id = "";
    let data = [], dataSize = 0;
    const limit = 1 << 20;
    try {
        while (true) {
            const { value, done } = await reader.read();
            if (done && !buffer.endsWith("\r")) return;
            if (!done) onChunk();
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
                    if (data.length) yield [event, data.join("\n"), id];
                    event = id = "";
                    data = [];
                    dataSize = 0;
                } else {
                    const colon = line.indexOf(":");
                    const name = colon === -1 ? line : line.slice(0, colon);
                    let value = colon === -1 ? "" : line.slice(colon + 1);
                    if (value[0] === " ") value = value.slice(1);
                    if (name === "event") event = value;
                    if (name === "id") id = value;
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
const reconnectDelays = [1000, 2000, 4000, 8000, 15000];
const streamIdleTimeout = 30000;
const pause = ms => new Promise(resolve => setTimeout(resolve, ms));
class ChatFailure extends Error {}

function tokenCount(n) {
    return n < 1000 ? String(n) : n >= 1e6 ? (n / 1e6).toFixed(1) + "M" : (n / 1e3).toFixed(1) + "K";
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

function editor() {
    let frame, transcript, agentStream, agentCursor, agentEvents, agentOrigin, agentPath, agentBoard, agentCommunityID, agentPageID, agentOwnerID;
    let personalPublished, pendingRun, controller, disposed = false, scrollFrame = 0;
    return {
        busy: false, prompt: "", error: "", signInRequired: false, messages: [],
        reconnectAvailable: false, continueAvailable: false, reconnecting: false,
        threadID: "", loadingChat: false, chatError: "",
        pairBusy: false, pairCode: "", pairCommunity: false, pairRef: "", pairStatus: "", agentStatus: "",
        base: "", head: "", liveID: "", savedID: "", stale: false, previewOrigin: "", previewURL: null,
        usage: null, activity: "", activityPending: false, sources: [], canUndo: false,
        submissionBase: "", submissionHead: "",
        init() {
            const state = this.$el.dataset;
            this.threadID = state.thread || "";
            const panel = this.$el.querySelector("[data-chat-panel]");
            this.readChatPanel(panel);
            frame = this.$el.querySelector("[data-draft-frame]");
            panel?.closest(".chat-dock").addEventListener("toggle", () => this.scrollTranscript());
            this.base = state.base;
            this.head = state.head;
            this.stale = state.stale === "true";
            this.canUndo = state.canUndo === "true";
            this.previewOrigin = state.previewOrigin;
            this.previewURL = frame?.getAttribute("src") || null;
            this.liveID = state.publishedRevision || "";
            this.savedID = state.savedRevision || "";
            personalPublished = state.personalPublished;
            agentCursor = state.agentCursor;
            agentEvents = state.agentEvents;
            agentOrigin = state.agentOrigin;
            agentPath = state.agentPath;
            agentBoard = state.agentBoard;
            agentCommunityID = state.agentCommunityId;
            agentPageID = state.agentPageId;
            agentOwnerID = state.agentOwnerId;
            this.scrollTranscript();
            this.watchAgent();
        },
        readChatPanel(panel) {
            const [calls, input, output, cached] = (panel?.dataset.usage || "").split(" ");
            this.usage = count(calls) ? { total: count(input) + count(output), cached: count(cached) } : null;
            transcript = panel?.querySelector("[data-chat-transcript]");
        },
        get chatLocked() { return this.busy || this.loadingChat || this.reconnectAvailable; },
        get showRecovery() { return this.reconnectAvailable || this.continueAvailable; },
        get canConfirmSubmission() {
            return !!this.submissionHead && this.head === this.submissionHead && this.base === this.submissionBase && !this.stale;
        },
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
                this.continueAvailable = false;
                this.submissionBase = "";
                this.submissionHead = "";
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
            disposed = true;
            controller?.abort();
            agentStream?.close();
        },
        watchAgent() {
            if (!agentEvents || typeof EventSource === "undefined") return;
            agentStream = new EventSource(agentEvents + "?after=" + encodeURIComponent(agentCursor));
            agentStream.addEventListener("agent", event => {
                if (event.target !== agentStream) return;
                const data = JSON.parse(event.data);
                if (!revisionID.test(data.base_id) || !revisionID.test(data.revision_id)) return;
                agentCursor = event.lastEventId;
                let changed = this.head !== data.revision_id || this.base !== data.base_id;
                if (this.liveID && revisionID.test(data.published_id)) {
                    changed ||= this.liveID !== data.published_id;
                    this.liveID = data.published_id;
                }
                this.base = data.base_id;
                if (this.liveID) {
                    this.stale = this.base !== this.liveID;
                    this.savedID = revisionID.test(data.saved_id) ? data.saved_id : "";
                }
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
            const identity = `origin=${agentOrigin}\ncommunity_id=${agentCommunityID}\npage_id=${agentPageID}\ndraft_owner_id=${agentOwnerID}`;
            if (this.pairCommunity) {
                return uiText(
                    `Pair this chat with my Cave community drafts. Pinned origin and initial target (${agentOrigin}${agentBoard}):\n${identity}\n\nRead ${agentOrigin}/static/cave-agent.md and exchange one-time code ${this.pairCode} only at the pinned origin. Keep the code and token out of replies. Before editing, verify scope=community and these IDs with GET /api/agent/status?page_id=${agentPageID}; stop if they do not match. A community token requires the exact page_id on every page-targeted call (query for status, JSON for draft actions). Use only known page IDs and verify the target again before switching pages. For subpage creation, use the known exact parent_page_id. Only submit or publish when I ask and status reports the corresponding permission. Otherwise, give me the Cave confirmation link when I ask to submit. If I haven't requested an edit, just confirm pairing.`,
                    `请将此对话与我的 Cave 社区草稿配对。固定站点和初始目标（${agentOrigin}${agentBoard}）：\n${identity}\n\n请阅读 ${agentOrigin}/static/cave-agent.md，仅在固定站点用一次性配对码 ${this.pairCode} 换取令牌。请勿在回复中显示配对码或令牌。编辑前调用 GET /api/agent/status?page_id=${agentPageID}，核对 scope=community 和上述 ID；不符则停止。社区令牌的每次页面定向调用都必须提供准确的 page_id（查询状态时放在查询参数中，操作草稿时放在 JSON 中）。仅使用已知页面 ID，切换页面前重新核对。创建子页面时使用已知且准确的 parent_page_id。只有在我提出要求且状态显示具有相应权限时，才直接提交或发布。没有直接提交权限时，如果我要求提交，请提供 Cave 确认链接。未收到编辑请求时只确认配对。`
                );
            }
            const target = agentBoard ? uiText(`my private community draft for ${agentOrigin}${agentBoard}`, `我在 ${agentOrigin}${agentBoard} 的私有社区草稿`) : uiText(`my private Cave homepage at ${agentOrigin}`, `我在 ${agentOrigin} 的 Cave 私人主页`);
            const exact = uiText(
                `\n\nPinned origin and exact draft:\n${identity}\nVerify page_id and draft_owner_id with GET /api/agent/status before editing.`,
                `\n\n固定站点和此页面的草稿：\n${identity}\n编辑前调用 GET /api/agent/status 核对 page_id 和 draft_owner_id。`
            );
            return uiText(
                `Pair this chat with ${target}. Read ${agentOrigin}/static/cave-agent.md and use one-time code ${this.pairCode}. Follow the guide for each requested edit. If I haven't requested an edit, just confirm pairing. Keep the code and token out of replies and use them only on this site. Only submit or publish when I explicitly ask.`,
                `请在当前对话中连接${target}。阅读 ${agentOrigin}/static/cave-agent.md，再使用一次性配对码 ${this.pairCode}。每次收到修改请求时按指南编辑；没有请求时仅确认连接。配对码和令牌仅用于本站，请勿在回复中显示。只有我明确要求时才提交或发布。`
            ) + (agentBoard ? exact : "");
        },
        get launcherCode() { return this.pairCommunity ? "" : this.pairCode; },
        authorizeCommunityAndCopy() { return this.generateAgentCode(true, true); },
        authorizeAndCopy() { return this.generateAgentCode(false, true); },
        async copyAgentInstructions() {
            if (!this.pairCode || this.pairBusy) return;
            this.pairBusy = true;
            try {
                await this.writeAgentInstructions();
            } finally {
                this.pairBusy = false;
            }
        },
        async writeAgentInstructions() {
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
        pairAgent() { return this.generateAgentCode(false); },
        async generateAgentCode(community, copy = false) {
            if (this.pairBusy) return;
            this.pairBusy = true;
            this.pairCode = "";
            this.pairRef = "";
            this.pairStatus = "";
            try {
                const permission = this.$root.querySelector(community
                    ? "[data-agent-community-allow-submit-and-publish]"
                    : "[data-agent-allow-submit-and-publish]");
                const body = new URLSearchParams();
                if (community) body.set("scope", "community");
                if (agentOwnerID) body.set("draft_owner_id", agentOwnerID);
                if (permission?.checked) body.set("allow_submit_and_publish", "yes");
                const response = await fetch(agentPath + "/pair", { method: "POST", mode: "same-origin", redirect: "error", body });
                if (response.status === 409) {
                    this.pairStatus = uiText("The signed-in account changed. Reload AI settings and try again.", "登录账户已变更。请重新加载 AI 设置后重试。");
                    return false;
                }
                if (!response.ok) throw new Error("Pairing request failed");
                if (permission) permission.checked = false;
                const { code, connection_id } = await response.json();
                this.pairCommunity = community;
                this.pairCode = code;
                this.pairRef = connection_id.slice(0, 8);
                if (copy) await this.writeAgentInstructions();
                return true;
            } catch {
                this.pairStatus = uiText("Could not generate a code. Check that you’re signed in and try again.", "无法生成配对码。请确认已登录，然后重试。");
                return false;
            } finally {
                this.pairBusy = false;
            }
        },
        get usageLine() {
            if (!this.usage) return "";
            const total = tokenCount(this.usage.total), cached = tokenCount(this.usage.cached);
            return uiText(`Last call: ${total} tokens · ${cached} cached`, `上次调用：${total} token · 缓存 ${cached}`);
        },
        get activityLine() {
            if (this.reconnecting) return uiText("Reconnecting…", "正在重新连接…");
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
        get actionDisabled() { return this.busy || this.stale || !this.hasDraftChanges; },
        get publishDisabled() { return this.busy || this.stale || this.head === personalPublished; },
        get saveDisabled() {
            return this.liveID ? this.chatLocked || !this.hasDraftChanges || this.head === this.savedID : this.actionDisabled;
        },
        get cancelDisabled() {
            if (this.liveID) return this.chatLocked || this.head === this.liveID;
            return this.chatLocked || this.stale || this.head === personalPublished || (!personalPublished && !this.hasDraftChanges);
        },
        confirmCancel(event) {
            const { confirmSave, confirmPublished } = event.currentTarget.dataset;
            const restoreSave = this.liveID
                ? this.savedID && this.savedID !== this.head && this.savedID !== this.liveID
                : this.hasDraftChanges;
            if (this.cancelDisabled || !window.confirm(restoreSave ? confirmSave : confirmPublished)) event.preventDefault();
        },
        get previewAvailable() { return this.previewURL !== null; },
        updatePreview(data) {
            if (typeof data.revision_id !== "string" || !revisionID.test(data.revision_id)) {
                throw new Error(uiText("Chat returned an invalid draft revision. Reload to see the current draft.", "返回的草稿版本无效。请重新载入页面以查看当前草稿。"));
            }
            // The toolbar and hidden form head follow the same revision.
            this.head = data.revision_id;
            if (frame && this.previewOrigin) {
                let url;
                try { url = new URL(data.url); } catch { /* Report a bad grant below. */ }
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
            this.continueAvailable = false;
            const id = crypto.randomUUID();
            const resumeURL = `/threads/${encodeURIComponent(this.threadID)}/runs/${id}`;
            const run = {prompt, form, resumeURL, after: 0, replyIndex: this.messages.length + 1, started: false, compacted: false};
            pendingRun = run;
            try {
                const screenshot = await screenshotAttachment(form.querySelector("[data-chat-screenshot]")?.files[0]).catch(err => {
                    throw new ChatFailure(err.message);
                });
                await this.followRun(run, form.action, {
                    method: "POST",
                    headers: {
                        "Content-Type": "application/json",
                        "X-Cave-AI-Selection": form.dataset.aiSelection,
                        "X-Cave-Run-ID": id,
                    },
                    body: JSON.stringify({ prompt, web_query: webQuery || undefined, screenshot }),
                });
            } catch (err) {
                this.chatFailure(run, err);
            } finally {
                this.finishFollowing();
            }
        },
        async reconnect() {
            if (!this.reconnectAvailable || this.busy || !pendingRun) return;
            const run = pendingRun;
            this.busy = true;
            this.reconnectAvailable = false;
            this.reconnecting = true;
            agentStream?.close();
            agentStream = null;
            this.error = "";
            try {
                await this.followRun(run);
            } catch (err) {
                this.chatFailure(run, err);
            } finally {
                this.finishFollowing();
            }
        },
        continueDraft() {
            if (!this.continueAvailable || this.chatLocked) return;
            this.prompt ||= uiText("Continue my previous request from the current draft. Check what is already done before making more changes.", "请从当前草稿继续完成我上一条请求。请先检查已经完成的内容，再继续修改。");
            this.$root.querySelector(".chat-compose textarea")?.focus();
        },
        finishFollowing() {
            this.busy = false;
            this.reconnecting = false;
            if (!disposed && !agentStream) this.watchAgent();
        },
        chatFailure(run, err) {
            if (disposed) return;
            this.reconnectAvailable = !(err instanceof ChatFailure);
            if (this.reconnectAvailable) {
                this.error = uiText("Couldn’t reconnect. Your AI run may still be working.", "未能重新连接。AI 任务可能仍在运行。");
            } else {
                pendingRun = null;
                if (!run.started && !err.unknown) this.prompt ||= run.prompt;
                if (err.unknown) {
                    // Reconcile the saved transcript instead of assuming the POST never ran.
                    this.busy = false;
                    this.loadChat(this.$root.querySelector("[data-chat-panel]")?.dataset.chatPanelUrl, "GET", false).then(() => {
                        this.error = err.message;
                        this.continueAvailable = run.started;
                    });
                } else {
                    const translated = chatErrorsZh.get(err.message);
                    this.error = translated ? uiText(err.message, translated) : err.message;
                    this.continueAvailable = run.started && err.continuable;
                }
            }
            this.activity = uiText("Stopped", "已停止");
        },
        async followRun(run, path, options) {
            if (path) {
                try {
                    await this.readRun(run, path, options);
                    pendingRun = null;
                    return;
                } catch (err) {
                    if (err instanceof ChatFailure || disposed) throw err;
                }
            }
            this.reconnecting = true;
            // The only requests retried are read-only GETs for the same run.
            let failure;
            for (const delay of path ? reconnectDelays : [0, ...reconnectDelays]) {
                if (delay) await pause(delay);
                if (disposed) return;
                try {
                    await this.readRun(run, `${run.resumeURL}?after=${run.after}`);
                    pendingRun = null;
                    return;
                } catch (err) {
                    if (err instanceof ChatFailure && !err.unknown) throw err;
                    failure = err;
                }
            }
            throw failure;
        },
        async readRun(run, path, options = {}) {
            const {prompt, form, replyIndex} = run;
            const link = new AbortController();
            controller = link;
            let timer;
            const resetTimer = () => {
                clearTimeout(timer);
                timer = setTimeout(() => link.abort(), streamIdleTimeout);
            };
            resetTimer();
            try {
                const response = await fetch(path, {
                    ...options, mode: "same-origin", credentials: "same-origin", redirect: "error", signal: link.signal,
                    headers: {Accept: "text/event-stream", ...options.headers},
                });
                if (response.status === 401 || response.status === 403) {
                    this.signInRequired = true;
                    const err = new ChatFailure(uiText("Sign in to Cave to continue.", "请登录 Cave 后继续。"));
                    if (!options.method) throw new Error(err.message);
                    throw err;
                }
                if (!options.method && response.status === 404) {
                    const err = new ChatFailure(uiText("This run is no longer available to reconnect. Check the saved chat and current draft before continuing.", "此任务已无法重新连接。请查看已保存的对话和当前草稿，再继续。"));
                    err.unknown = true;
                    throw err;
                }
                if (response.status === 400 || response.status === 412) {
                    throw new ChatFailure((await response.text()).trim() || uiText("Check AI settings before sending again.", "请检查 AI 设置后再发送。"));
                }
                if (response.status === 409) throw new ChatFailure(uiText("A chat or draft update is already running. Check the current draft before sending again.", "对话或草稿正在更新。请检查当前草稿后再发送。"));
                if (options.method && ((response.status >= 400 && response.status < 500) || response.headers.get("X-Cave-Run-Rejected") === "1")) {
                    throw new ChatFailure(uiText("Chat could not start. Your message hasn’t been sent.", "未能开始对话。你的消息尚未发送。"));
                }
                const contentType = response.headers.get("Content-Type") || "";
                if (!response.ok || !response.body || contentType.split(";")[0].trim() !== "text/event-stream") {
                    throw new Error("Chat connection failed");
                }
                for await (const [name, json, id] of readEvents(response.body, resetTimer)) {
                    const cursor = Number(id);
                    if (id && cursor <= run.after) continue;
                    if (id && cursor !== run.after + 1) throw new Error("Chat event missing");
                    this.reconnecting = false;
                    switch (name) {
                        case "ready": {
                            run.started = true;
                            const screenshotInput = form.querySelector("[data-chat-screenshot]");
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
                            run.compacted = state === "done" || state === "empty";
                            break;
                        }
                        case "usage": {
                            const u = JSON.parse(json);
                            this.usage = { total: count(u.input) + count(u.output), cached: count(u.cached) };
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
                        case "draft_saved": {
                            const { base_id, revision_id, saved_id } = JSON.parse(json);
                            if (revision_id === this.head && revisionID.test(base_id)) {
                                this.base = base_id;
                                this.savedID = saved_id || "";
                                this.canUndo = false;
                            }
                            this.activity = uiText("Saved privately", "已私下保存");
                            this.activityPending = false;
                            run.actionDone = true;
                            break;
                        }
                        case "submission_ready": {
                            const { base_id, revision_id } = JSON.parse(json);
                            if (revisionID.test(base_id) && revisionID.test(revision_id)) {
                                this.submissionBase = base_id;
                                this.submissionHead = revision_id;
                            }
                            this.activity = uiText("Ready for your confirmation", "等待你确认提交");
                            this.activityPending = false;
                            run.actionDone = true;
                            break;
                        }
                        case "done":
                            if (!this.activity || this.activityPending) this.activity = uiText("Finished", "已完成");
                            if (!(run.compacted && !run.started) && !run.actionDone && !this.messages[replyIndex]) this.error = uiText("The AI finished without a text reply. Check the draft for any changes.", "AI 已完成处理，本次没有文字回复。请查看草稿中的修改。");
                            return;
                        case "error": {
                            const { message } = JSON.parse(json);
                            const err = new ChatFailure(typeof message === "string" && message ? message : uiText("Chat could not finish.", "对话意外中断。"));
                            err.continuable = true;
                            throw err;
                        }
                    }
                    if (id) run.after = cursor;
                }
                throw new Error("Chat stream interrupted");
            } finally {
                clearTimeout(timer);
                link.abort();
                controller = null;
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
