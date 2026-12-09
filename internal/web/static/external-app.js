const panel = document.getElementById("cave-external-app");
const appHost = panel.querySelector("[data-app-host]");
const openLink = panel.querySelector("[data-open-app]");
const loadButton = panel.querySelector("[data-load-app]");
const mount = panel.querySelector("[data-app-frame]");

function externalURL(value) {
    if (typeof value !== "string" || value.length > 2048 || /[\\\s\x00-\x1f\x7f]/.test(value)) return null;
    let url;
    try { url = new URL(value); } catch { return null; }
    const host = url.hostname.replace(/\.$/, "");
    // The browser fetches the URL. Reject literal IPs, local hostnames and
    // Cave itself. This is not a DNS check or a guarantee about redirects.
    if (url.protocol !== "https:" || url.username || url.password ||
        !/^[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z][a-z0-9-]*$/.test(host) ||
        /\.(?:localhost|local|internal|test|invalid|onion)$/.test(host)) return null;
    for (const frame of document.querySelectorAll("iframe[data-cave-preview]")) {
        if (frame.src && new URL(frame.src).hostname.replace(/\.$/, "") === host) return null;
    }
    if (host === location.hostname.replace(/\.$/, "")) return null;
    return url;
}

window.addEventListener("message", event => {
    const type = event.data?.type;
    if (panel.open || event.origin !== "null" || !event.source || !navigator.userActivation.isActive ||
        (type !== "cave:open-app" && type !== "cave:join-community")) return;
    const source = Array.from(document.querySelectorAll("iframe[data-cave-preview]"))
        .find(frame => frame.contentWindow === event.source);
    if (!source) return;
    if (type === "cave:join-community") {
        // The trusted page chooses the community; the iframe cannot supply a URL or join anyone.
        if (source.dataset.communityJoin) location.assign(source.dataset.communityJoin);
        return;
    }
    const url = externalURL(event.data.url);
    if (!url) return;
    // The sandboxed page can only request a prompt; it cannot load the app.
    // Clear the old frame even if a close event is still queued.
    closeApp();
    appHost.textContent = url.host;
    openLink.href = url.href;
    loadButton.hidden = false;
    panel.showModal();
});

loadButton.addEventListener("click", () => {
    if (!panel.open || loadButton.hidden) return;
    const frame = document.createElement("iframe");
    frame.title = appHost.textContent;
    frame.referrerPolicy = "no-referrer";
    frame.setAttribute("sandbox", "allow-scripts allow-forms allow-popups");
    frame.setAttribute("allow", "fullscreen *; camera 'none'; microphone 'none'; geolocation 'none'; payment 'none'; display-capture 'none'");
    frame.src = openLink.href;
    mount.replaceChildren(frame);
    loadButton.hidden = true;
});

function closeApp() {
    mount.replaceChildren();
    openLink.removeAttribute("href");
}
panel.addEventListener("close", () => { if (!panel.open) closeApp(); });
window.addEventListener("pagehide", () => {
    if (panel.open) panel.close();
    closeApp();
});
