const panel = document.getElementById("cave-external-app");
const appHost = panel.querySelector("[data-app-host]");
const openLink = panel.querySelector("[data-open-app]");
const loadButton = panel.querySelector("[data-load-app]");
const mount = panel.querySelector("[data-app-frame]");
const blockedSchemes = new RegExp(panel.dataset.blockedSchemes);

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

const revisionID = /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/;
const filePart = /^(?!\.)[a-zA-Z0-9._-]+(?<!\.)$/;

function linkedCommunityDestination(source, url) {
    const links = source.closest(".community")?.querySelector("script[data-cave-public-links]");
    if (!links) return null;
    let nav;
    try { nav = JSON.parse(links.textContent); } catch { return null; }
    if (url.origin === location.origin) {
        if (url.href !== url.origin + url.pathname || !Object.hasOwn(nav.paths, url.pathname)) return null;
        return nav.paths[url.pathname];
    }
    if (url.origin !== nav.previewOrigin || url.href !== url.origin + url.pathname + url.hash) return null;
    // Allow reader files and passage anchors only beneath an exact published
    // same-community preview. The separate preview server still checks the
    // current publication and file existence and applies its normal sandbox.
    const [, route, slug, ...parts] = url.pathname.split("/");
    if (route !== "live" || parts.length === 0 || !Object.hasOwn(nav.previews, slug)) return null;
    if (revisionID.test(parts[0]) && parts.length > 1 && parts.shift() !== nav.previews[slug]) return null;
    const file = parts.join("/");
    if (file && (file.length > 255 || !parts.every(part => filePart.test(part)) || !/\.(?:html|txt)$/.test(file))) return null;
    // Standalone HTML no longer has a parent to supply Cave's selected language.
    if (!file.endsWith(".txt") && document.documentElement.lang === "zh-CN") url.searchParams.set("lang", "zh-CN");
    return url.href;
}

window.addEventListener("message", event => {
    const type = event.data?.type;
    if (panel.open || event.origin !== "null" || !event.source || !navigator.userActivation.isActive ||
        !["cave:open-app", "cave:join-community", "cave:page-action", "cave:page-link"].includes(type)) return;
    const source = Array.from(document.querySelectorAll("iframe[data-cave-preview]"))
        .find(frame => frame.contentWindow === event.source);
    if (!source) return;
    if (type === "cave:join-community") {
        // The trusted page chooses the community; the iframe cannot supply a URL or join anyone.
        if (source.dataset.communityJoin) location.assign(source.dataset.communityJoin);
        return;
    }
    if (type === "cave:page-action") {
        if (event.data.action === "members" && source.dataset.communityJoin) location.assign(source.dataset.communityJoin);
        return;
    }
    if (type === "cave:page-link") {
        const raw = event.data.url;
        if (typeof raw !== "string" || raw.length > 2048 || /[\\\s\x00-\x1f\x7f]/.test(raw)) return;
        let url;
        try { url = new URL(raw); } catch { return; }
        const scheme = url.protocol.slice(0, -1);
        if (url.username || url.password || blockedSchemes.test(scheme) || raw.length <= url.protocol.length) return;
        const web = scheme === "https" || scheme === "http";
        const communityDestination = web && linkedCommunityDestination(source, url);
        if (communityDestination) {
            if (event.data.newTab === true) window.open(communityDestination, "_blank", "noopener,noreferrer");
            else location.assign(communityDestination);
            return;
        }
        const publicPage = url.pathname === "/forum" || /^\/(forum|members)\/[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/.test(url.pathname);
        if (web && url.origin === location.origin && publicPage && !url.search) {
            location.assign(url.href);
            return;
        }
        closeApp();
        appHost.textContent = web ? url.host : url.href;
        openLink.href = url.href;
        loadButton.hidden = true;
        panel.showModal();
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
