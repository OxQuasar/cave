(() => {
    const root = document.querySelector('[data-project-board]');
    if (!root) return;
    const find = s => root.querySelector(s);
    const board = 'projects';
    const list = find('[data-project-list]'), more = find('[data-project-more]');
    const compose = find('[data-project-compose]'), status = find('[data-project-status]');
    const entry = find('[data-project-entry]');
    const zh = document.documentElement.lang.startsWith('zh') || navigator.language.startsWith('zh');
    const t = (en, cn) => zh ? cn : en;
    if (zh) {
        for (const [s, text] of Object.entries({
            '[data-project-mode]': '草稿测试模式：项目改动不会公开。', '[data-project-compose] summary': '发布项目', '[data-project-more]': '载入更多',
        })) find(s).textContent = text;
    }
    let cursor, busy = false, refreshNeeded = false;
    function makeForm(before) {
        const form = find('[data-project-form]').content.firstElementChild.cloneNode(true);
        const input = Object.fromEntries([...form.querySelectorAll('[name]')].map(node => [node.name, node]));
        if (zh) {
            for (const [key, label] of Object.entries({title: '项目名称', body: '项目简介', needs: '需要什么帮助？', contact: '公开联系链接'})) {
                input[key].parentElement.firstChild.textContent = label + ' ';
            }
        }
        for (const [key, value] of Object.entries({title: before?.title, body: before?.body, needs: before?.fields?.needs, contact: before?.fields?.contact})) {
            input[key].value = value || '';
        }
        const button = form.querySelector('[data-project-submit]');
        button.textContent = before ? t('Review changes', '检查修改') : t('Review and publish', '检查并发布');
        button.addEventListener('click', async () => {
            for (const error of form.querySelectorAll('[data-error]')) error.textContent = '';
            status.textContent = '';
            if (Object.values(input).some(node => !node.reportValidity())) return;
            const {title, body, needs, contact} = Object.fromEntries(Object.entries(input).map(([name, node]) => [name, node.value]));
            const content = {title, body, fields: {needs, contact}};
            button.disabled = true;
            try {
                const outcome = await (before ? cave.posts.edit(board, before.id, content) : cave.posts.publish(board, content));
                if (outcome.status === 'cancelled') return;
                if (!before) {
                    compose.open = false;
                    for (const node of Object.values(input)) node.value = '';
                }
                await afterAction(outcome);
            } catch (err) {
                status.textContent = err.message;
                for (const message of form.querySelectorAll('[data-error]')) message.textContent = err.fields?.[message.dataset.error] || '';
            } finally { button.disabled = false; }
        });
        return form;
    }
    function card(post, permissions) {
        const node = find('[data-project-card]').content.firstElementChild.cloneNode(true);
        node.id = 'project-' + post.id;
        const inCard = s => node.querySelector(s);
        inCard('[data-project-title]').textContent = post.title;
        inCard('[data-project-alias]').textContent = post.alias;
        inCard('[data-project-body]').textContent = post.body;
        inCard('[data-project-needs]').textContent = post.fields?.needs || '';
        if (zh) {
            inCard('[data-project-alias]').parentElement.firstChild.textContent = '发布者：';
            inCard('strong').textContent = '需要的帮助';
            inCard('summary').textContent = '操作';
        }
        const contact = inCard('[data-project-contact]');
        const raw = post.fields?.contact;
        if (raw && /^(https?:\/\/|mailto:)/i.test(raw)) {
            contact.href = raw;
            contact.rel = 'noreferrer';
            contact.textContent = t('Contact project', '联系发布者');
            contact.hidden = false;
            if (parent !== window) contact.addEventListener('click', event => { event.preventDefault(); cave.openLink(raw); });
        }
        const menu = inCard('[data-project-actions]');
        for (const action of ['edit', 'delete', 'hide']) {
            if (!permissions?.[action]) continue;
            menu.hidden = false;
            const button = inCard(`[data-action="${action}"]`);
            button.hidden = false;
            if (zh) button.textContent = {edit: '编辑', delete: '删除', hide: '隐藏'}[action];
            button.addEventListener('click', async () => {
                status.textContent = '';
                if (action === 'edit') {
                    const existing = node.querySelector('.project-fields');
                    if (existing) existing.remove();
                    else node.append(makeForm(post));
                    return;
                }
                button.disabled = true;
                try {
                    const outcome = await cave.posts[action](board, post.id);
                    if (outcome.status !== 'cancelled') await afterAction(outcome);
                } catch (err) { status.textContent = err.message; }
                finally { button.disabled = false; }
            });
        }
        return node;
    }
    async function afterAction(outcome) {
        status.textContent = outcome.status === 'simulated' ? t('Test change applied in this draft only.', '测试改动只在草稿内生效。') : t('Project board updated.', '项目板已更新。');
        await load(true);
    }
    async function load(reset) {
        if (busy) { refreshNeeded ||= reset; return; }
        busy = true;
        more.disabled = true;
        try {
            const result = await cave.posts.list(board, {cursor: reset ? undefined : cursor});
            let access;
            if (parent !== window && location.hash.startsWith('#cave-storage=')) {
                access = await cave.posts.access(board, result.items.slice(0, 50).map(post => post.id));
            }
            if (reset) list.replaceChildren();
            for (const post of result.items) list.append(card(post, access?.items[post.id] || (access?.draft ? {edit:true, delete:true, hide:true} : null)));
            if (!list.children.length) {
                const empty = document.createElement('p');
                empty.textContent = t('No projects yet.', '还没有项目。');
                list.append(empty);
            }
            compose.hidden = !access?.canPublish;
            find('[data-project-mode]').hidden = !access?.draft;
            entry.hidden = !access?.entry;
            entry.textContent = access?.entry === '/enter' ? t('Check entry status', '查看加入状态') : t('Sign in to post a project', '登录后发布项目');
            cursor = result.nextCursor;
            more.hidden = !cursor;
            more.textContent = t('Load more', '载入更多');
        } catch (err) {
            status.textContent = err.message;
            more.hidden = false;
            more.textContent = t('Try again', '重试');
            refreshNeeded = false;
        } finally {
            busy = more.disabled = false;
            if (refreshNeeded) { refreshNeeded = false; void load(true); }
        }
    }
    entry.addEventListener('click', () => cave.enter());
    more.addEventListener('click', () => void load(!cursor));
    compose.append(makeForm());
    void load(true);
})();
