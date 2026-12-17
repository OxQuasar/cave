(() => {
    const frames = new WeakMap();
    const selector = '[data-fit-preview] > iframe[data-cave-preview]';
    const heightProperty = '--cave-preview-height';
    let nextCheck = 0;

    function stop(frame, state) {
        state.port?.close();
        state.port = state.check = null;
        frame.style.removeProperty(heightProperty);
    }

    function setHeight(frame, state, height) {
        if (height === frame.style.getPropertyValue(heightProperty)) return true;
        const now = performance.now();
        if (now - state.windowStart >= 1000) {
            state.windowStart = now;
            state.changes = 0;
        }
        if (++state.changes > 12) {
            // Break resize feedback. Reopening a port cannot reset this budget.
            stop(frame, state);
            return false;
        }
        frame.style.setProperty(heightProperty, height);
        return true;
    }

    addEventListener('message', ({data, origin, source, ports}) => {
        if (data !== 'cave:fit-preview-ready' || origin !== 'null' || !source || ports.length !== 1) return;
        const frame = Array.from(document.querySelectorAll(selector)).find(frame => frame.contentWindow === source);
        if (!frame) return;
        let state = frames.get(frame);
        if (!state) frames.set(frame, state = {port: null, check: null, changes: 0, windowStart: 0});
        state.port?.close();
        const [port] = ports;
        state.port = port;
        state.check = null;
        // A newly ready document must measure from the default viewport.
        if (!setHeight(frame, state, '')) return;
        let height, point, pending = false;
        port.onmessage = ({data}) => {
            if (!frame.isConnected || state.port !== port) return;
            if (state.check && data?.check === state.check.id) {
                state.check = null;
                return;
            }
            if (state.check?.expired) return;
            if (typeof data === 'number') height = data;
            else if (Number.isInteger(data?.reveal)) point = data.reveal;
            else return;
            if (pending) return;
            pending = true;
            setTimeout(() => {
                pending = false;
                if (!frame.isConnected || state.port !== port || state.check?.expired) {
                    height = point = undefined;
                    return;
                }
                // Never hide iframe scrolling; unsupported layouts still need it.
                if (height !== undefined) {
                    const next = Number.isInteger(height) && height > 0 && height <= 262144 ? `${height}px` : '';
                    height = undefined;
                    if (!setHeight(frame, state, next)) return;
                }
                // Keep any requested scroll inside the focused frame, and
                // require a recent actual interaction, not persistent focus alone.
                if (point !== undefined && document.activeElement === frame && navigator.userActivation?.isActive &&
                    frame.style.getPropertyValue(heightProperty) && point >= 0 && point < frame.clientHeight) {
                    const y = frame.getBoundingClientRect().top + point;
                    if (y < 0 || y >= innerHeight - 16) scrollBy(0, y - 16);
                }
                point = undefined;
            }, 16);
        };
    });

    document.addEventListener('load', ({target: frame}) => {
        const state = frames.get(frame);
        if (!state?.port) return;
        // Load may mean slow assets finished, or a different document took
        // over. Ask the current window to acknowledge on the existing port.
        const check = state.check = {id: ++nextCheck, expired: false};
        frame.contentWindow.postMessage({type: 'cave:fit-preview-check', check: check.id}, '*');
        setTimeout(() => {
            if (state.check !== check) return;
            // Drop stale geometry, but allow a slow frame to confirm later.
            check.expired = true;
            frame.style.removeProperty(heightProperty);
        }, 500);
    }, true);
})();
