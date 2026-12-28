'use strict';
(() => {
    const search = document.getElementById('suggestion-search');
    if (!search) {
        return;
    }
    const list = document.querySelector('.suggestions');
    const groups = [...list.querySelectorAll('.suggestion-group')].map(group => ({
        group,
        counter: group.querySelector('.suggestion-count'),
        rows: [...group.querySelectorAll('[data-suggestion]')].map(row => ({
            row,
            text: row.dataset.suggestion.toLowerCase()
        }))
    }));
    function filterSuggestions() {
        const query = search.value.toLowerCase().trim();
        let total = 0;
        for (const [index, { group, rows, counter }] of groups.entries()) {
            let count = 0;
            for (const { row, text } of rows) {
                const matches = text.includes(query);
                if (row.hidden === matches) {
                    row.hidden = !matches;
                }
                if (matches) {
                    count++;
                }
            }
            counter.textContent = String(count);
            total += count;
            group.hidden = !count;
            group.open = count > 0 && (query !== '' || index === 0);
        }
        document.getElementById('no-suggestions').hidden = !groups.length || total > 0;
        list.scrollTop = 0;
    }
    search.addEventListener('input', filterSuggestions);
    search.closest('dialog').addEventListener('close', () => {
        search.value = '';
        filterSuggestions();
    });
    if (search.value) {
        filterSuggestions();
    }
})();
