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

function isPublicPreview(url) {
    // The configured reader origin is separate from the app. Only its public
    // route bypasses the warning; the server validates the publication and file.
    if (url.origin !== panel.dataset.previewOrigin) return false;
    const path = /^\/live\/[a-z0-9][a-z0-9-]{0,62}\/(.*)$/.exec(url.pathname)?.[1];
    return path === "" || /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}\/$/.test(path) ||
        /^(?:[a-zA-Z0-9_-][a-zA-Z0-9._-]*\/)*[a-zA-Z0-9_-][a-zA-Z0-9._-]*\.(?:html|txt)$/.test(path);
}

function needsCaveConfirmation(url) {
    // Transient activation alone does not prove that a preview visitor meant
    // to open a private tool or acknowledge a notice. Those links need a
    // trusted click. Decode and clean paths like the server's router does.
    let decoded;
    try { decoded = decodeURIComponent(url.pathname); } catch { return true; }
    const segments = [];
    for (const part of decoded.split("/")) {
        if (part === "..") segments.pop();
        else if (part && part !== ".") segments.push(part);
    }
    const path = "/" + segments.join("/");
    return url.searchParams.has("message") ||
        path === "/notifications" || path.startsWith("/threads/") ||
        /^\/pages\/[^/]+\/(?:editor|threads|source\/draft|draft\/submission)$/.test(path) ||
        /^\/shared\/[^/]+\/p\/agent--/.test(path) ||
        ((path === "/personal" || path.startsWith("/shared/")) &&
            (url.searchParams.getAll("view").includes("draft") || url.searchParams.has("thread")));
}

function showLinkPanel(url, { internal = false, canLoad = false, newTab = false } = {}) {
    closeApp();
    for (const el of panel.querySelectorAll("[data-cave-notice]")) el.hidden = !internal;
    for (const el of panel.querySelectorAll("[data-offsite-notice]")) el.hidden = internal;
    appHost.textContent = internal && url.origin === location.origin ? url.pathname : (url.host || url.href);
    openLink.href = url.href;
    openLink.target = internal && !newTab ? "_self" : "_blank";
    loadButton.hidden = !canLoad;
    panel.showModal();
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
        // Older links to the app may use HTTP. Upgrade that exact host without
        // contacting the insecure endpoint or trusting any other host or port.
        if (url.protocol === "http:" && location.protocol === "https:" && url.host === location.host) url.protocol = "https:";
        const internal = web && url.origin === location.origin;
        const publicPreview = web && isPublicPreview(url);
        if ((internal && needsCaveConfirmation(url)) || (web && url.origin === panel.dataset.previewOrigin && !publicPreview)) {
            showLinkPanel(url, { internal: true, newTab: event.data.newTab === true });
            return;
        }
        if (internal || publicPreview) {
            // Standalone HTML inherits the selected language if the reader
            // link does not specify one.
            if (publicPreview && /(?:\/|\.html)$/.test(url.pathname) && !url.searchParams.has("lang") && document.documentElement.lang === "zh-CN") {
                url.searchParams.set("lang", "zh-CN");
            }
            if (event.data.newTab === true) window.open(url.href, "_blank", "noopener,noreferrer");
            else location.assign(url.href);
            return;
        }
        showLinkPanel(url);
        return;
    }
    const url = externalURL(event.data.url);
    if (!url) return;
    // The sandboxed page can only request a prompt; it cannot load the app.
    showLinkPanel(url, { canLoad: true });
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
