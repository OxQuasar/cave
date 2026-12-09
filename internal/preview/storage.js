const nonce = /^#cave-storage=([a-f0-9]{32})$/.exec(location.hash)?.[1];
const path = location.pathname;

function request(op, key, value) {
    return new Promise((resolve, reject) => {
        if (!nonce || parent === window) {
            reject(new Error("Open this page inside Cave to use browser storage."));
            return;
        }
        if (typeof key !== "string" || key.length < 1 || key.length > 128) {
            reject(new TypeError("Use a storage key between 1 and 128 characters."));
            return;
        }
        const { port1, port2 } = new MessageChannel();
        const timer = setTimeout(() => {
            port1.close();
            reject(new Error("Cave page storage is unavailable."));
        }, 2000);
        port1.onmessage = ({ data }) => {
            clearTimeout(timer);
            port1.close();
            if (data?.ok) resolve(data.value);
            else reject(new Error(data?.error || "Cave page storage is unavailable."));
        };
        parent.postMessage({ type: "cave:storage", nonce, path, op, key, value }, appOrigin, [port2]);
    });
}

const storage = Object.freeze({
    get: key => request("get", key),
    async set(key, value) {
        const json = JSON.stringify(value);
        if (json === undefined) throw new TypeError("Cave storage only accepts JSON values.");
        if (json.length > 256 * 1024 || new TextEncoder().encode(json).length > 256 * 1024) throw new Error("Page storage limit reached (256 KiB).");
        await request("set", key, json);
    },
    delete: key => request("delete", key),
});
window.cave = { ...window.cave, storage };
