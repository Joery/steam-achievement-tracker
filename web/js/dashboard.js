'use strict';
(() => {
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
        function dismissMessage() {
            document.getElementById('dashboard-message')?.remove();
        }
        document.getElementById('dismiss-message')?.addEventListener('click', dismissMessage);
        function updateView(changed = false) {
            const view = viewName(filter);
            const params = new URLSearchParams(location.search);
            if (changed) {
                if (view === 'all')
                    params.delete('view');
                else
                    params.set('view', view);
            }
            if (changed || params.has('message')) {
                params.delete('message');
                const query = params.toString();
                history.replaceState(history.state, '', location.pathname + (query ? '?' + query : '') + location.hash);
            }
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
            dismissMessage();
            filter = button.dataset.filter;
            updateView(true);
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
            rows.sort((a, b) => direction * (
                ['id', 'my', 'total', 'percent'].includes(key)
                    ? Number(a.dataset[key]) - Number(b.dataset[key])
                    : a.dataset[key].localeCompare(b.dataset[key], undefined, { numeric: true, sensitivity: 'base' })
            ));
            rows.forEach(row => tbody.append(row));
            document.querySelectorAll('[data-sort]').forEach(b => {
                b.querySelector('span').textContent = b === button ? (direction === 1 ? '↑' : '↓') : '↕';
                b.closest('th').setAttribute('aria-sort', b === button ? (direction === 1 ? 'ascending' : 'descending') : 'none');
            });
        }));
        updateView();
        apply();
    }
    const suggestions = document.getElementById('suggestion-search');
    suggestions?.addEventListener('input', () => {
        const q = suggestions.value.toLowerCase().trim();
        document.querySelectorAll('[data-suggestion]').forEach(row => {
            row.hidden = !row.dataset.suggestion.toLowerCase().includes(q);
        });
        document.querySelectorAll('.suggestion-group').forEach(group => group.hidden = !group.querySelector('.suggestion-row:not([hidden])'));
    });
})();
