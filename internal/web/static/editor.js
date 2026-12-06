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
                if (end > limit) throw new Error("Chat response exceeded the stream limit.");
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
                        if (dataSize > limit) throw new Error("Chat response exceeded the stream limit.");
                        data.push(value);
                    }
                }
            }
            buffer = buffer.slice(start);
            if (buffer.length > limit) throw new Error("Chat response exceeded the stream limit.");
        }
    } finally {
        await reader.cancel().catch(() => {});
        reader.releaseLock();
    }
}

const revisionID = /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/;

function editor() {
    let frame, transcript, agentStream, agentCursor, agentOrigin;
    let scrollFrame = 0;
    return {
        busy: false, prompt: "", error: "", signInRequired: false, messages: [],
        pairBusy: false, pairCode: "", pairStatus: "", agentStatus: "", agentConnection: "",
        base: "", head: "", stale: false, previewOrigin: "", previewURL: null,
        init() {
            const state = this.$el.dataset;
            frame = this.$el.querySelector("[data-draft-frame]");
            transcript = this.$el.querySelector("[data-chat-transcript]");
            transcript?.closest(".chat-dock").addEventListener("toggle", () => this.scrollTranscript());
            this.base = state.base;
            this.head = state.head;
            this.stale = state.stale === "true";
            this.previewOrigin = state.previewOrigin;
            this.previewURL = state.preview || null;
            agentCursor = state.agentCursor;
            agentOrigin = state.agentOrigin;
            this.agentConnection = state.agentConnection || "";
            this.scrollTranscript();
            this.watchAgent();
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
            if (!event.repeat && !this.busy && !button.disabled) form.requestSubmit(button);
        },
        destroy() {
            agentStream?.close();
        },
        watchAgent() {
            if (agentCursor === undefined) return;
            agentStream = new EventSource("/personal/agent/events?after=" + encodeURIComponent(agentCursor));
            agentStream.addEventListener("agent", event => {
                if (event.target !== agentStream) return;
                const data = JSON.parse(event.data);
                if (!revisionID.test(data.base_id) || !revisionID.test(data.revision_id)) return;
                agentCursor = event.lastEventId;
                if (this.head !== data.revision_id) this.updatePreview(data);
                this.base = data.base_id;
                if (data.kind === "message") this.agentStatus = "Message received. Your local agent is working…";
                if (data.kind === "failed") this.agentStatus = "Local agent edit interrupted. Check the agent window for details.";
                if (data.kind === "complete") this.agentStatus = "Local agent finished with no page changes.";
                if (data.kind === "draft_updated") this.agentStatus = "Local agent updated your draft. Apply to save it.";
            });
        },
        get agentInstructions() {
            if (!this.pairCode) return "";
            return `Pair this chat with my private Cave homepage at ${agentOrigin}. Read ${agentOrigin}/static/cave-agent.md and use one-time code ${this.pairCode}. For each edit request, follow the guide to read and update the current draft. If I haven't asked for an edit yet, just confirm pairing. Keep the code and token out of replies and use them only on this site. I will apply changes in Cave.`;
        },
        async authorizeAndCopy() {
            if (await this.setPairing("pair")) await this.copyAgentInstructions();
        },
        async copyAgentInstructions() {
            if (!this.pairCode) return;
            try {
                await navigator.clipboard.writeText(this.agentInstructions);
                this.pairStatus = "Copied. Paste the instructions into your agent chat.";
            } catch {
                this.pairStatus = "Copy the instructions above and paste them into your agent chat.";
                await this.$nextTick();
                const field = this.$el.querySelector("[data-agent-instructions]");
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
                const response = await fetch("/personal/agent/" + action, { method: "POST", redirect: "error" });
                if (!response.ok) throw new Error("Pairing request failed");
                if (action === "pair") {
                    this.pairCode = (await response.json()).code;
                    this.agentConnection = "Pairing code ready. Reload AI settings after connecting to see the expiry.";
                } else {
                    this.pairStatus = "Local agent disconnected.";
                    this.agentConnection = "Not connected.";
                }
                return true;
            } catch {
                this.pairStatus = "Could not update the connection. Check that you’re signed in and try again.";
                return false;
            } finally {
                this.pairBusy = false;
            }
        },
        get hasDraftChanges() { return this.base !== this.head; },
        get noDraftChanges() { return !this.hasDraftChanges; },
        get actionDisabled() { return this.busy || this.stale || !this.hasDraftChanges; },
        get previewAvailable() { return this.previewURL !== null; },
        updatePreview(data) {
            if (typeof data.revision_id !== "string" || !revisionID.test(data.revision_id)) {
                throw new Error("Chat returned an invalid draft revision. Reload to see the current draft.");
            }
            if (this.previewOrigin) {
                let url;
                try { url = new URL(data.url); } catch { /* Report a bad grant below. */ }
                // The Alpine CSP build does not evaluate directives on iframes.
                if (url && `${url.protocol}//${url.host}` === this.previewOrigin && !url.username && !url.password) {
                    frame.src = url.href;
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
            // The hidden form head follows the preview; the captured base does not.
            this.head = data.revision_id;
        },
        async send(event) {
            const prompt = this.prompt.trim();
            if (!prompt || this.busy) return;
            this.busy = true;
            agentStream?.close();
            agentStream = null;
            this.error = "";
            this.signInRequired = false;
            this.prompt = "";
            const replyIndex = this.messages.length + 1;
            let started = false;
            try {
                const response = await fetch(event.currentTarget.action, {
                    method: "POST", mode: "same-origin", credentials: "same-origin", redirect: "error",
                    headers: {
                        "Content-Type": "application/json", Accept: "text/event-stream",
                        "X-Cave-AI-Selection": event.currentTarget.dataset.aiSelection,
                    },
                    body: JSON.stringify({ prompt }),
                });
                if (response.status === 401) {
                    this.signInRequired = true;
                    throw new Error("You’re not signed in to Cave. Sign in to send your message.");
                }
                if (response.status === 412) {
                    throw new Error((await response.text()).trim() || "Check AI settings before sending again.");
                }
                if (response.status === 409) throw new Error("A chat or draft update is already running. Reload to see the current draft.");
                const contentType = response.headers.get("Content-Type") || "";
                if (!response.ok || !response.body || contentType.split(";")[0].trim() !== "text/event-stream") {
                    throw new Error("Chat could not start. Try again or reload the editor.");
                }
                started = true;
                this.messages.push({ id: replyIndex - 1, role: "You", text: prompt });
                this.scrollTranscript();
                for await (const [name, json] of readEvents(response.body)) {
                    switch (name) {
                        case "text_delta": {
                            const { text } = JSON.parse(json);
                            if (typeof text === "string" && text) {
                                if (!this.messages[replyIndex]) {
                                    this.messages.push({ id: replyIndex, role: "Assistant", text: "" });
                                }
                                this.messages[replyIndex].text += text;
                                this.scrollTranscript();
                            }
                            break;
                        }
                        case "preview_updated":
                            this.updatePreview(JSON.parse(json));
                            break;
                        case "done":
                            if (!this.messages[replyIndex]) this.error = "The AI finished without a text reply. Check the draft for any changes.";
                            return;
                        case "error": {
                            const { message } = JSON.parse(json);
                            throw new Error(typeof message === "string" && message ? message : "Chat could not finish.");
                        }
                    }
                }
                throw new Error("The chat stream ended early. Reload to see saved messages and edits.");
            } catch (err) {
                if (!started) this.prompt ||= prompt;
                this.error = err instanceof Error ? err.message : "Chat could not finish.";
            } finally {
                this.busy = false;
                // Reconcile the final revision and replay any intervening events.
                this.watchAgent();
            }
        },
    };
}

document.addEventListener("alpine:init", () => window.Alpine.data("caveEditor", editor), { once: true });
// The official CSP CDN build starts Alpine automatically. Register first.
import("./vendor/alpine-csp-3.17.5.min.js");
