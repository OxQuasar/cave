(() => {
    const base = new URL("./data/", document.currentScript.src);
    const name = /^[a-z][a-z0-9-]{0,31}$/;
    const nonce = /^#cave-storage=([a-f0-9]{32})$/.exec(location.hash)?.[1];
    const path = location.pathname;
    async function list(dataset, { limit, cursor } = {}) {
        if (limit !== undefined && (!Number.isInteger(limit) || limit < 1 || limit > 50)) {
            throw new TypeError("Cave data limit must be an integer from 1 to 50.");
        }
        const url = new URL(dataset, base);
        if (limit !== undefined) url.searchParams.set("limit", limit);
        if (cursor != null) {
            if (typeof cursor !== "string") throw new TypeError("Use the nextCursor returned by Cave.");
            url.searchParams.set("cursor", cursor);
        }
        const response = await fetch(url, { credentials: "omit", redirect: "error" }).catch(() => {
            throw new Error("This Cave dataset is unavailable. Check the dataset or reload the page.");
        });
        if (!response.ok) throw new Error("Could not load Cave data.");
        return response.json();
    }
    function requireName(value) {
        if (typeof value !== "string" || !name.test(value)) throw new TypeError("Use a named Cave dataset or board.");
    }
    const data = Object.freeze({
        async list(dataset, options) {
            requireName(dataset);
            return list(dataset, options);
        },
    });
    function postDialog(type, board, details) {
        requireName(board);
        if (!nonce || parent === window || !navigator.userActivation.isActive) {
            throw new Error("Open this page inside Cave and start from a click.");
        }
        return new Promise((resolve, reject) => {
            const {port1, port2} = new MessageChannel();
            const timer = setTimeout(() => {
                port1.close();
                reject(new Error("Cave did not open a post dialog."));
            }, 4000);
            port1.onmessage = ({data}) => {
                clearTimeout(timer);
                if (data?.status === "opened") return;
                port1.close();
                if (data?.status) resolve(data);
                else reject(new Error(data?.error || "Could not open the post dialog."));
            };
            parent.postMessage({type, board, ...details, nonce, path}, appOrigin, [port2]);
        });
    }
    const posts = Object.freeze({
        async list(board, options) {
            requireName(board);
            return list("posts/" + board, options);
        },
        async compose(board, content = {}) {
            const payload = JSON.stringify(content);
            if (typeof payload !== "string" || payload.length > 40 * 1024) throw new TypeError("Invalid post content.");
            return postDialog("cave:compose-post", board, {payload});
        },
        async delete(board, id) {
            if (typeof id !== "string" || !/^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/.test(id)) {
                throw new TypeError("Use the post ID returned by Cave.");
            }
            return postDialog("cave:delete-post", board, {id});
        },
    });
    function open(action) {
        if (!["projects", "members", "forum"].includes(action)) throw new TypeError("Unknown Cave page action.");
        parent.postMessage({type: "cave:page-action", action}, "*");
    }
    function openLink(url) {
        parent.postMessage({type: "cave:page-link", url}, "*");
    }
    window.cave = { ...window.cave, data, posts, open, openLink };
})();
