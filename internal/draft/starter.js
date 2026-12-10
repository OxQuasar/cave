(async () => {
    const make = (tag, text) => Object.assign(document.createElement(tag), {textContent:text});
    const link = (name, url) => {
        const a = make('a', name);
        a.href = url; a.rel = 'noopener noreferrer';
        if (parent !== window) a.addEventListener('click', event => {
            event.preventDefault(); cave.openLink(url);
        });
        return a;
    };
    const zh = (await cave.getLanguage()) === 'zh-CN';
    const error = zh ? '无法加载，请重试。' : 'Could not load. Try again.';
    if (zh) {
        const labels = {projects: '项目面板', forum: '论坛帖子'};
        for (const node of document.querySelectorAll('[data-cave-label]')) {
            if (Object.hasOwn(labels, node.dataset.caveLabel)) node.textContent = labels[node.dataset.caveLabel];
        }
    }
    for (const node of document.querySelectorAll('[data-cave-action]')) {
        const action = node.dataset.caveAction;
        if (zh && action === 'forum') node.textContent = '浏览或发布讨论';
        if (zh && action === 'projects') node.textContent = '发布或管理项目';
        node.addEventListener('click', () => cave.open(action));
    }
    const fields = document.querySelectorAll('[data-cave-field]');
    if (fields.length) cave.data.list('page').then(({items:[page]}) => {
        for (const node of fields) {
            node.textContent = page[node.dataset.caveField] || '';
            node.hidden = !node.textContent;
        }
    }).catch(() => { for (const node of fields) node.textContent = error; });
    for (const node of document.querySelectorAll('[data-cave-list]')) {
        const kind = node.dataset.caveList;
        let cursor;
        const more = make('button', zh ? '载入更多' : 'Load more');
        more.type = 'button';
        const load = async () => {
            more.disabled = true;
            try {
                const result = await cave.data.list(kind, {cursor});
                for (const item of result.items) {
                    if (kind === 'bookmarks') {
                        const li = make('li', ''); li.append(link(item.title || item.url, item.url)); node.append(li);
                    } else {
                        const article = make('article', '');
                        if (kind === 'projects') {
                            article.id = 'project-' + item.id;
                            article.append(make('h3', item.title), make('p', item.description), make('strong', zh ? '需要的帮助' : 'Help needed'), make('p', item.needs));
                            if (item.contactURL) article.append(link(zh ? '联系发布者' : 'Contact project', item.contactURL));
                        } else {
                            const h = make('h3', ''); h.append(link(item.title, item.url));
                            article.append(h, make('p', item.body));
                        }
                        node.append(article);
                    }
                }
                cursor = result.nextCursor;
                more.hidden = !cursor;
            } catch { more.textContent = error; more.hidden = false; }
            finally { more.disabled = false; }
        };
        node.after(more); more.hidden = true;
        more.addEventListener('click', load);
        void load();
    }
})();
