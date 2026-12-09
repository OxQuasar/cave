const preview = document.querySelector('.proposal-preview');
const button = preview.querySelector('[data-preview-fullscreen]');
const tab = preview.querySelector('[data-preview-tab]');

if (document.fullscreenEnabled && preview.requestFullscreen) {
    button.hidden = false;
    document.addEventListener('fullscreenchange', () => {
        button.textContent = document.fullscreenElement === preview ? button.dataset.exitLabel : button.dataset.enterLabel;
    });
    button.addEventListener('click', async () => {
        if (document.fullscreenElement === preview) {
            await document.exitFullscreen();
            return;
        }
        try {
            await preview.requestFullscreen();
        } catch {
            // The pinned preview remains available if the browser blocks fullscreen.
            button.hidden = true;
            tab.focus();
        }
    });
}
