const form = document.querySelector('[data-rebase-form]');
for (const button of form.querySelectorAll('[data-merge-ai]')) {
    button.addEventListener('click', async () => {
        const file = button.dataset.mergeAi;
        const status = button.parentElement.querySelector('[data-merge-status]');
        const body = new URLSearchParams({action: 'suggest', file});
        for (const name of ['base_id', 'head_id', 'live_id', 'thread_id']) body.set(name, form.elements[name].value);
        const source = form.elements[`text-${file}`];
        const choice = form.elements[`choice-${file}`];
        const initialText = source.value, initialChoice = choice.value;
        for (const action of form.querySelectorAll('[data-merge-ai]')) action.disabled = true;
        status.textContent = form.dataset.aiWait;
        try {
            const response = await fetch(form.getAttribute('action'), {
                method: 'POST', mode: 'same-origin', redirect: 'error',
                headers: {'X-Cave-AI-Selection': form.dataset.aiSelection}, body,
            });
            if (!response.ok) {
                status.textContent = response.headers.get('Content-Type')?.startsWith('text/plain')
                    ? (await response.text()).trim() || form.dataset.aiError : form.dataset.aiError;
                return;
            }
            const {text, thread_id} = await response.json();
            if (typeof text !== 'string') throw new Error('Missing suggestion');
            if (thread_id) form.elements.thread_id.value = thread_id;
            if (source.value !== initialText || choice.value !== initialChoice) {
                status.textContent = form.dataset.aiChanged;
                return;
            }
            source.value = text;
            choice.value = 'edit';
            status.textContent = form.dataset.aiDone;
        } catch {
            status.textContent = form.dataset.aiError;
        } finally {
            for (const action of form.querySelectorAll('[data-merge-ai]')) action.disabled = false;
        }
    });
}
