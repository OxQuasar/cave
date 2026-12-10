(() => {
    const member = document.currentScript.dataset.member;
    const count = document.querySelector("[data-online-count]");
    let pending = false;
    let stopped = false;

    async function refreshPresence() {
        if (document.visibilityState !== "visible" || pending || stopped) return;
        pending = true;
        try {
            const ping = await fetch("/api/presence", {
                method: "POST",
                headers: {"X-Cave-Presence-User": member},
                signal: AbortSignal.timeout(8000),
            });
            if (ping.status === 401 || ping.status === 403) {
                stopped = true;
                if (count) count.textContent = "—";
                return;
            }
            if (!count || document.visibilityState !== "visible") return;
            const response = await fetch("/admin/online", {redirect: "error", signal: AbortSignal.timeout(8000)});
            if (!response.ok) throw new Error();
            const {count: online} = await response.json();
            count.textContent = online;
        } catch {
            if (count) count.textContent = "—";
        } finally {
            pending = false;
        }
    }

    document.addEventListener("visibilitychange", refreshPresence);
    window.addEventListener("pageshow", event => { if (event.persisted) void refreshPresence(); });
    setInterval(refreshPresence, 30000);
    void refreshPresence();
})();
