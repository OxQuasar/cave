(() => {
    const quota = 256 * 1024;
    const uuid = "[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}";
    const id = new RegExp(`^${uuid}$`);
    const grant = new RegExp(`^/p/(${uuid})\\.`);
    const noncePattern = /^#cave-storage=([a-f0-9]{32})$/;
    const frameSelector = "iframe[data-storage-page]";
    const prefix = "cave:page-storage:v1:";
    const encoder = new TextEncoder();

    function channel(frame) {
        if (!frame?.getAttribute("src")) return null;
        const url = new URL(frame.src);
        const nonce = noncePattern.exec(url.hash)?.[1];
        const { storagePage: page, storageDrafter: drafter, storageBase: base } = frame.dataset;
        const path = url.pathname;
        if (!nonce || !id.test(page)) return null;
        if (path.startsWith("/live/")) return { nonce, path, scope: prefix + "public:" + page };
        if (id.test(drafter) && (base === undefined || id.test(base)) && grant.exec(path)?.[1] === page) {
            // A new shared base can contain code by another member. Do not
            // let that code inherit an earlier draft's browser data.
            return { nonce, path, scope: prefix + "draft:" + page + ":" + drafter + (base ? ":" + base : "") };
        }
        return null;
    }

    function refreshClear() {
        const button = document.querySelector("[data-clear-page-storage]");
        if (!button) return;
        const active = channel(document.querySelector(frameSelector));
        try { button.hidden = !active || localStorage.getItem(active.scope) === null; }
        catch { button.hidden = true; }
    }

    addEventListener("message", event => {
        const request = event.data;
        if (request?.type !== "cave:storage" || event.origin !== "null" || event.ports.length !== 1) return;
        const [port] = event.ports;
        const frame = Array.from(document.querySelectorAll(frameSelector)).find(node => node.contentWindow === event.source);
        const active = channel(frame);
        // WindowProxy survives iframe navigation. Require the capability from
        // the Cave-assigned URL; never send values back to a WindowProxy.
        if (!active || request.nonce !== active.nonce || request.path !== active.path) {
            port.close();
            return;
        }

        let result;
        try {
            const { op, key, value } = request;
            if (typeof key !== "string" || key.length < 1 || key.length > 128) throw new Error("Invalid storage key.");
            const raw = localStorage.getItem(active.scope);
            const entries = new Map(raw === null ? [] : JSON.parse(raw));
            switch (op) {
                case "get":
                    result = entries.get(key);
                    break;
                case "set": {
                    if (typeof value !== "string" || value.length > quota || encoder.encode(value).length > quota) throw new Error("Page storage limit reached (256 KiB).");
                    entries.set(key, JSON.parse(value));
                    const next = JSON.stringify(Array.from(entries));
                    if (encoder.encode(next).length > quota) throw new Error("Page storage limit reached (256 KiB).");
                    localStorage.setItem(active.scope, next);
                    break;
                }
                case "delete":
                    if (entries.delete(key)) {
                        if (entries.size) localStorage.setItem(active.scope, JSON.stringify(Array.from(entries)));
                        else localStorage.removeItem(active.scope);
                    }
                    break;
                default:
                    throw new Error("Unknown storage operation.");
            }
            port.postMessage({ ok: true, value: result });
        } catch (err) {
            port.postMessage({ ok: false, error: err.name === "QuotaExceededError" ? "This browser’s storage is full." : err.message });
        } finally {
            port.close();
        }
        if (request.op !== "get") refreshClear();
    });

    document.addEventListener("DOMContentLoaded", () => {
        refreshClear();
        document.querySelector("[data-clear-page-storage]")?.addEventListener("click", event => {
            const active = channel(document.querySelector(frameSelector));
            if (!active || !confirm(event.currentTarget.dataset.confirm)) return;
            localStorage.removeItem(active.scope);
            refreshClear();
        });
        const frame = document.querySelector(frameSelector);
        if (frame) new MutationObserver(refreshClear).observe(frame, { attributes: true, attributeFilter: ["src"] });
    });
    addEventListener("storage", event => {
        if (event.key === null || event.key.startsWith(prefix)) refreshClear();
    });
})();
