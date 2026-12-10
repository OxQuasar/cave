(() => {
    addEventListener('message', event => {
        if (event.data?.type !== 'cave:page-language' || event.origin !== 'null' || !event.source || event.ports.length !== 1) return;
        const [port] = event.ports;
        // The locale is public. Do not use this channel for member data or permissions.
        for (const frame of document.querySelectorAll('iframe[data-cave-preview]')) {
            if (frame.contentWindow !== event.source) continue;
            port.postMessage(document.documentElement.lang);
            break;
        }
        port.close();
    });
})();
