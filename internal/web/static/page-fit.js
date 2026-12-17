(() => {
    const channels = new WeakMap();
    const heightProperty = '--cave-preview-height';
    document.addEventListener('load', ({target: frame}) => {
        if (!(frame instanceof HTMLIFrameElement) ||
            !frame.matches('[data-fit-preview] > iframe[data-cave-preview]')) return;
        channels.get(frame)?.close();
        frame.style.removeProperty(heightProperty);
        const {port1, port2} = new MessageChannel();
        channels.set(frame, port1);
        let height, point, pending = false, changes = 0, windowStart = 0;
        port1.onmessage = ({data}) => {
            if (typeof data === 'number') height = data;
            else if (Number.isInteger(data?.reveal)) point = data.reveal;
            else return;
            if (pending) return;
            pending = true;
            setTimeout(() => {
                pending = false;
                if (!frame.isConnected || channels.get(frame) !== port1) return;
                // Never hide iframe scrolling; unsupported layouts still need it.
                if (height !== undefined) {
                    const next = Number.isInteger(height) && height > 0 && height <= 262144 ? `${height}px` : '';
                    height = undefined;
                    if (next !== frame.style.getPropertyValue(heightProperty)) {
                        const now = performance.now();
                        if (now - windowStart >= 1000) {
                            windowStart = now;
                            changes = 0;
                        }
                        if (++changes > 12) {
                            // Break resize feedback (including alternating heights).
                            port1.close();
                            frame.style.removeProperty(heightProperty);
                            return;
                        }
                        frame.style.setProperty(heightProperty, next);
                    }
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
        // The preview has an opaque origin. This port carries no app data.
        frame.contentWindow.postMessage('cave:fit-preview', '*', [port2]);
    }, true);
})();
