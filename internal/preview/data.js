(() => {
    const base = new URL("./data/", document.currentScript.src);
    const data = Object.freeze({
        async list(dataset, { limit, cursor } = {}) {
            if (typeof dataset !== "string" || !/^[a-z][a-z0-9-]{0,31}$/.test(dataset)) {
                throw new TypeError("Use a named Cave dataset.");
            }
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
        },
    });
    window.cave = { ...window.cave, data };
})();
