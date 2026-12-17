// This runs in the opaque preview. It reports layout, never receives app data.
if (window !== parent && typeof ResizeObserver === 'function') {
    addEventListener('message', function connect(event) {
        if (event.source !== parent || event.origin !== appOrigin ||
            event.data !== 'cave:fit-preview' || event.ports.length !== 1) return;
        removeEventListener('message', connect);
        const [port] = event.ports;
        const root = document.documentElement;
        const body = document.body;
        if (!body) return;

        let pending = false, lastHeight = -1, closed = false, initialFragment = true;
        function measure() {
            pending = false;
            const viewport = root.clientHeight;
            const rect = body.getBoundingClientRect();
            const bottom = rect.top + scrollY + Math.max(body.scrollHeight, rect.height) +
                (parseFloat(getComputedStyle(body).marginBottom) || 0);
            // The root scroll height has the current iframe height as a floor.
            // Ignore that floor when the document's own box can shrink.
            const height = Math.ceil(Math.max(1, bottom, root.scrollHeight > viewport ? root.scrollHeight : 0));
            if (closed && height >= viewport - 1) {
                // A min-height measured in vh can mask a closing shelf until
                // the iframe goes back to its normal viewport height.
                lastHeight = -1;
                port.postMessage(0);
            } else if (height !== lastHeight) {
                lastHeight = height;
                port.postMessage(height);
            }
            closed = false;
            if (initialFragment && height <= viewport) {
                initialFragment = false;
                reveal(document.querySelector(':target'));
            }
        }
        function queue() {
            if (!pending) {
                pending = true;
                // A focused link or disclosure can also change a partly
                // off-screen frame, where animation callbacks may be paused.
                setTimeout(measure, 16);
            }
        }
        function toggle(event) {
            if (event.target instanceof HTMLDetailsElement && !event.target.open) closed = true;
            queue();
        }
        const observer = new ResizeObserver(queue);
        observer.observe(root);
        observer.observe(body);
        addEventListener('resize', queue);
        document.addEventListener('toggle', toggle, true);
        // Cross-origin fragment and focus scrolling can stop at the iframe.
        // Keep the browser's navigation/focus behavior; report only the point.
        function reveal(target) {
            if (target instanceof Element) {
                const rect = target.getBoundingClientRect();
                if (rect.width || rect.height) port.postMessage({reveal: Math.round(rect.top + scrollY)});
            }
        }
        const revealFragment = () => reveal(document.querySelector(':target'));
        addEventListener('hashchange', revealFragment);
        document.addEventListener('click', event => {
            const link = event.target.closest?.('a[href]');
            if (!event.defaultPrevented && link?.href === location.href && location.hash) revealFragment();
        });
        document.addEventListener('focusin', event => reveal(event.target));
        queue();
    });
}
