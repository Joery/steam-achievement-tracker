'use strict';
(() => {
    const root = document.documentElement;
    let preference = null;
    try {
        preference = localStorage.getItem('sat-theme');
    }
    catch (_) { }
    root.dataset.bsTheme = preference || (window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark');
    const themeToggle = document.getElementById('theme-toggle');
    function updateThemeLabel() {
        if (!themeToggle)
            return;
        const label = root.dataset.bsTheme === 'dark' ? 'Light mode' : 'Dark mode';
        themeToggle.title = label;
        themeToggle.setAttribute('aria-label', label);
    }
    updateThemeLabel();
    themeToggle?.addEventListener('click', () => {
        root.dataset.bsTheme = root.dataset.bsTheme === 'dark' ? 'light' : 'dark';
        try {
            localStorage.setItem('sat-theme', root.dataset.bsTheme);
        }
        catch (_) { }
        updateThemeLabel();
    });
    const tz = document.getElementById('timezone');
    if (tz) {
        if (!tz.value && tz.dataset.detectZone) {
            try {
                tz.value = Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC';
            } catch (_) {
                tz.value = 'UTC';
            }
        }
        fetch('/timezones.json').then(response => response.json()).then(zones => {
            const list = document.getElementById('timezones');
            const fragment = document.createDocumentFragment();
            for (const zone of zones) {
                const option = document.createElement('option');
                option.value = zone;
                fragment.append(option);
            }
            list.replaceChildren(fragment);
        }).catch(() => {});
    }
    const domain = document.getElementById('domain');
    if (domain) {
        domain.value = location.hostname || 'localhost';
        document.getElementById('copy-domain').addEventListener('click', async () => {
            const info = document.getElementById('domain-status');
            try {
                if (navigator.clipboard && window.isSecureContext) {
                    await navigator.clipboard.writeText(domain.value);
                } else {
                    domain.select();
                    if (!document.execCommand('copy')) throw Error('Copy failed');
                }
                info.textContent = 'Domain copied.';
            } catch (_) {
                domain.select();
                info.textContent = 'Copy the selected domain manually.';
            }
        });
    }
    const setupButton = document.getElementById('setup-submit');
    setupButton?.form.addEventListener('submit', () => {
        setupButton.disabled = true;
        setupButton.textContent = 'Validating Steam connection…';
        document.getElementById('setup-progress').hidden = false;
    });
    const testButton = document.getElementById('test-connection');
    testButton?.form.addEventListener('submit', () => {
        testButton.disabled = true;
        document.getElementById('test-connection-label').textContent = 'Testing…';
    });
    document.querySelectorAll('[data-open]').forEach(button => button.addEventListener('click', () => document.getElementById(button.dataset.open)?.showModal()));
    document.querySelectorAll('[data-rename-id]').forEach(button => {
        button.addEventListener('click', () => {
            document.getElementById('rename-id').value = button.dataset.renameId;
            document.getElementById('rename-name').value = button.dataset.renameName;
            document.getElementById('rename').showModal();
        });
    });
    document.querySelectorAll('[data-close]').forEach(button => button.addEventListener('click', () => button.closest('dialog')?.close()));
    document.querySelectorAll('dialog').forEach(dialog => dialog.addEventListener('click', event => { if (event.target === dialog) {
        const r = dialog.getBoundingClientRect();
        if (event.clientX < r.left || event.clientX > r.right || event.clientY < r.top || event.clientY > r.bottom)
            dialog.close();
    } }));
    const tbody = document.querySelector('#games-table tbody');
    if (tbody) {
        const rows = [...tbody.rows];
        const filters = ['all', 'Completed', 'Recomplete', 'In progress', 'Unknown', 'Hidden'];
        const viewName = value => value.toLowerCase().replace(/ /g, '-');
        const currentView = new URLSearchParams(location.search).get('view');
        let filter = filters.find(value => viewName(value) === currentView) || 'all';
        const syncForms = document.querySelectorAll('form[action="/sync"]');
        let sortKey = 'name';
        let direction = 1;
        const search = document.getElementById('game-search');
        function updateView() {
            const view = viewName(filter);
            const params = new URLSearchParams(location.search);
            if (view === 'all')
                params.delete('view');
            else
                params.set('view', view);
            const query = params.toString();
            history.replaceState(null, '', location.pathname + (query ? '?' + query : '') + location.hash);
            syncForms.forEach(form => {
                form.action = view === 'all' ? '/sync' : `/sync?view=${view}`;
            });
        }
        function apply() {
            const q = search.value.toLowerCase().trim();
            let n = 0;
            let tabTotal = 0;
            const counts = new Map();
            for (const row of rows) {
                const hidden = row.dataset.hidden === 'true';
                const matches = row.dataset.name.toLowerCase().includes(q) || row.dataset.id.includes(q);
                const inTab = filter === 'Hidden' ? hidden : !hidden && (filter === 'all' || filter === row.dataset.status);
                const visible = inTab && matches;
                if (matches) {
                    const status = hidden ? 'Hidden' : row.dataset.status;
                    counts.set(status, (counts.get(status) || 0) + 1);
                    if (!hidden)
                        counts.set('all', (counts.get('all') || 0) + 1);
                }
                row.hidden = !visible;
                if (inTab)
                    tabTotal++;
                if (visible)
                    n++;
            }
            document.getElementById('visible-count').textContent = `${n} of ${tabTotal} games`;
            document.getElementById('no-games').hidden = n !== 0;
            document.querySelectorAll('.filter').forEach(button => {
                button.querySelector('.filter-count').textContent = String(counts.get(button.dataset.filter) || 0);
                button.classList.toggle('active', button.dataset.filter === filter);
                button.setAttribute('aria-pressed', String(button.dataset.filter === filter));
            });
        }
        search.addEventListener('input', apply);
        document.querySelectorAll('[data-filter]').forEach(button => button.addEventListener('click', () => {
            filter = button.dataset.filter;
            updateView();
            apply();
        }));
        document.querySelectorAll('[data-sort]').forEach(button => button.addEventListener('click', () => {
            const key = button.dataset.sort;
            if (key === sortKey)
                direction *= -1;
            else {
                sortKey = key;
                direction = ['my', 'total', 'percent', 'date'].includes(key) ? -1 : 1;
            }
            rows.sort((a, b) => direction * (['id', 'my', 'total', 'percent'].includes(key) ? Number(a.dataset[key]) - Number(b.dataset[key]) : a.dataset[key].localeCompare(b.dataset[key], undefined, { numeric: true, sensitivity: 'base' })));
            rows.forEach(row => tbody.append(row));
            document.querySelectorAll('[data-sort]').forEach(b => { b.querySelector('span').textContent = b === button ? (direction === 1 ? '↑' : '↓') : '↕'; b.closest('th').setAttribute('aria-sort', b === button ? (direction === 1 ? 'ascending' : 'descending') : 'none'); });
        }));
        updateView();
        apply();
    }
    const suggestions = document.getElementById('suggestion-search');
    suggestions?.addEventListener('input', () => { const q = suggestions.value.toLowerCase().trim(); document.querySelectorAll('[data-suggestion]').forEach(row => { row.hidden = !row.dataset.suggestion.toLowerCase().includes(q); }); document.querySelectorAll('.suggestion-group').forEach(group => group.hidden = !group.querySelector('.suggestion-row:not([hidden])')); });
    const sync = document.getElementById('sync-strip');
    if (sync) {
        let wasRunning = sync.dataset.running === 'true';
        const initialArtworkRevision = Number(sync.dataset.artworkRevision || 0);
        async function poll() {
            try {
                const response = await fetch('/api/sync', { cache: 'no-store', credentials: 'same-origin' });
                if (!response.ok || response.redirected)
                    return;
                const status = await response.json();
                sync.dataset.running = String(status.running);
                document.getElementById('sync-button').disabled = status.running;
                document.getElementById('sync-message').textContent = status.message || 'Ready to sync';
                document.getElementById('sync-progress').max = status.total || 1;
                document.getElementById('sync-progress').value = status.done;
                document.getElementById('sync-count').textContent = status.progress_text || '';
                sync.dataset.warning = String(status.warning);
                document.getElementById('last-sync').textContent = status.last_sync ? `Last full sync: ${status.last_sync}` : 'No full sync yet';
                document.getElementById('next-sync').textContent = `Next scheduled sync: ${status.next_sync || 'Disabled'}`;
                document.getElementById('full-summary').textContent = status.individual ? status.full_summary || '' : '';
                document.getElementById('sync-details').hidden = !status.running || status.individual;
                document.getElementById('sync-good').textContent = `${status.with_achievements} with achievements`;
                document.getElementById('sync-zero').textContent = `${status.zero_unlocks} not started`;
                document.getElementById('sync-no').textContent = `${status.no_achievements} without achievements`;
                document.getElementById('sync-unknown').textContent = `${status.personal_unavailable + status.support_unknown} unknown`;
                const notice = document.getElementById('release-notice');
                const update = status.update;
                if (notice && update) {
                    if (update.available) {
                        const link = document.createElement('a');
                        link.href = update.release_url || 'https://github.com/Joery/steam-achievement-tracker/releases';
                        link.className = 'update-available';
                        link.target = '_blank';
                        link.rel = 'noopener noreferrer';
                        link.textContent = `Version ${update.latest} available`;
                        notice.replaceChildren(' · ', link);
                    } else if (update.checked && !update.error) {
                        const current = document.createElement('span');
                        current.className = 'update-current';
                        current.textContent = 'Up to date';
                        notice.replaceChildren(' · ', current);
                    } else {
                        notice.textContent = '';
                    }
                }
                const artworkChanged = Number(status.artwork_revision || 0) !== initialArtworkRevision && !status.artwork_pending;
                if (!status.running && (wasRunning || artworkChanged)) {
                    if (!document.querySelector('dialog[open]')) {
                        location.reload();
                        return;
                    }
                }
                else {
                    wasRunning = status.running;
                }
            }
            catch (_) { }
            setTimeout(poll, 3000);
        }
        poll();
    }
})();
