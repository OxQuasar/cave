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
    let frame, agentStream, agentCursor;
    return {
        busy: false, prompt: "", error: "", messages: [],
        pairBusy: false, pairCode: "", pairStatus: "", agentStatus: "",
        base: "", head: "", stale: false, previewOrigin: "", previewURL: null,
        init() {
            const state = this.$el.dataset;
            frame = this.$el.querySelector("[data-draft-frame]");
            this.base = state.base;
            this.head = state.head;
            this.stale = state.stale === "true";
            this.previewOrigin = state.previewOrigin;
            this.previewURL = state.preview || null;
            agentCursor = state.agentCursor;
            this.watchAgent();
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
                if (data.kind === "message" || data.kind === "published" || this.head !== data.revision_id) {
                    this.updatePreview(data);
                }
                this.base = data.base_id;
                if (data.kind === "message") this.agentStatus = "Message received. Your local agent is working…";
                if (data.kind === "failed") this.agentStatus = "Local agent edit interrupted. Check the agent window for details.";
                if (data.kind === "complete") this.agentStatus = "Local agent finished with no page changes.";
                if (data.kind === "published") this.agentStatus = "Local agent changes are live on your private homepage.";
            });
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
                if (!response.ok) throw new Error("Could not update the connection. Check your login and try again.");
                if (action === "pair") this.pairCode = (await response.json()).code;
                else this.pairStatus = "Local agent disconnected.";
            } catch (err) {
                this.pairStatus = err.message;
            } finally {
                this.pairBusy = false;
            }
        },
        get hasDraftChanges() { return this.base !== this.head; },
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
            this.error = "";
            this.prompt = "";
            const replyIndex = this.messages.length + 1;
            this.messages.push(
                { id: replyIndex - 1, role: "You", text: prompt },
                { id: replyIndex, role: "Assistant", text: "" },
            );
            try {
                const response = await fetch(event.currentTarget.action, {
                    method: "POST", mode: "same-origin", credentials: "same-origin", redirect: "error",
                    headers: { "Content-Type": "application/json", Accept: "text/event-stream" },
                    body: JSON.stringify({ prompt }),
                });
                if (response.status === 401) throw new Error("Your session expired. Sign in again to chat.");
                if (response.status === 409) throw new Error("A chat or draft update is already running. Reload to see the current draft.");
                const contentType = response.headers.get("Content-Type") || "";
                if (!response.ok || !response.body || contentType.split(";")[0].trim() !== "text/event-stream") {
                    throw new Error("Chat could not start. Try again or reload the editor.");
                }
                for await (const [name, json] of readEvents(response.body)) {
                    switch (name) {
                        case "text_delta": {
                            const { text } = JSON.parse(json);
                            if (typeof text === "string") this.messages[replyIndex].text += text;
                            break;
                        }
                        case "preview_updated":
                            this.updatePreview(JSON.parse(json));
                            break;
                        case "done":
                            return;
                        case "error": {
                            const { message } = JSON.parse(json);
                            throw new Error(typeof message === "string" && message ? message : "Chat could not finish.");
                        }
                    }
                }
                throw new Error("The chat stream ended early. Reload to see saved messages and edits.");
            } catch (err) {
                this.error = err instanceof Error ? err.message : "Chat could not finish.";
            } finally {
                this.busy = false;
                // Both streams can update the frame during a browser run.
                // Reconcile the final revision and replay any intervening events.
                agentStream?.close();
                this.watchAgent();
            }
        },
    };
}

document.addEventListener("alpine:init", () => window.Alpine.data("caveEditor", editor), { once: true });
// The official CSP CDN build starts Alpine automatically. Register first.
import("./vendor/alpine-csp-3.17.5.min.js");
