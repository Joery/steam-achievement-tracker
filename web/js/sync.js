'use strict';
(() => {
    const sync = document.getElementById('sync-strip');
    if (sync) {
        let wasRunning = sync.dataset.running === 'true';
        const initialArtworkRevision = Number(sync.dataset.artworkRevision || 0);
        const bar = document.getElementById('sync-progress');
        const fill = bar.querySelector('.sync-fill');
        const segments = [...fill.children];
        const number = new Intl.NumberFormat('en-US');
        function paintBar() {
            const total = Number(bar.dataset.total);
            const done = Number(bar.dataset.done);
            const preparing = bar.dataset.preparing === 'true';
            bar.hidden = !preparing && !total;
            let visible = 0;
            for (const segment of segments) {
                const count = Number(segment.dataset.count);
                segment.hidden = !count;
                if (!count) {
                    continue;
                }
                visible++;
                segment.style.flexGrow = String(count);
                const label = segment.getAttribute('aria-label');
                segment.dataset.tooltip = label + ': ' + number.format(count) + ' of ' + number.format(done) + ' processed';
            }
            fill.style.width = (total ? 100 * done / total : 0) + '%';
            fill.style.minWidth = 'min(100%, ' + visible * 36 + 'px)';
        }
        function updateBar(status) {
            const { counts, preparing } = status.banner;
            bar.dataset.preparing = String(preparing);
            bar.dataset.animate = String(status.running && !status.individual);
            bar.dataset.total = counts.total;
            bar.dataset.done = counts.done;
            segments[0].dataset.count = counts.with_achievements + counts.no_achievements;
            segments[1].dataset.count = counts.warnings;
            segments[2].dataset.count = counts.errors;
            paintBar();
        }
        paintBar();
        const toggle = document.getElementById('sync-toggle');
        const details = document.getElementById('sync-details');
        let expanded = false;
        try {
            expanded = sessionStorage.getItem('sat-sync-details') === 'open';
        } catch (_) {}
        function showDetails() {
            details.hidden = toggle.hidden || !expanded;
            toggle.setAttribute('aria-expanded', String(!details.hidden));
        }
        toggle.addEventListener('click', () => {
            expanded = !expanded;
            showDetails();
            try {
                sessionStorage.setItem('sat-sync-details', expanded ? 'open' : 'closed');
            } catch (_) {}
        });
        showDetails();
        let lastReasons;
        function updateReasons(notes) {
            const key = JSON.stringify(notes);
            if (key === lastReasons) {
                return;
            }
            const fragment = document.createDocumentFragment();
            for (const note of notes) {
                const row = document.createElement('div');
                row.className = 'sync-reason';
                const text = document.createElement('div');
                text.textContent = note.text;
                row.append(text);
                if (note.apps?.length) {
                    const ids = document.createElement('div');
                    ids.className = 'sync-ids';
                    ids.append(document.getElementById('sync-note-icon').content.cloneNode(true), ' ');
                    for (const [index, app] of note.apps.entries()) {
                        const link = document.createElement('a');
                        link.href = '/settings?test_id=' + encodeURIComponent(app.id) + '#diagnostics';
                        link.dataset.tooltip = app.name;
                        link.textContent = app.id;
                        ids.append(index ? ', ' : '', link);
                    }
                    if (note.more) {
                        ids.append(' ' + note.more);
                    }
                    row.append(ids);
                }
                fragment.append(row);
            }
            document.getElementById('sync-reasons').replaceChildren(fragment);
            lastReasons = key;
        }
        function updateDetails(banner) {
            const counts = banner.counts;
            toggle.hidden = !counts.total;
            showDetails();
            document.getElementById('sync-good').textContent = number.format(counts.with_achievements);
            document.getElementById('sync-no').textContent = number.format(counts.no_achievements);
            const without = document.getElementById('sync-without');
            if (banner.without_hint) {
                without.dataset.tooltip = banner.without_hint;
                without.toggleAttribute('data-hint', true);
                without.tabIndex = 0;
            } else {
                delete without.dataset.tooltip;
                without.removeAttribute('data-hint');
                without.removeAttribute('tabindex');
            }
            document.getElementById('sync-warnings').textContent = number.format(counts.warnings);
            document.getElementById('sync-errors').textContent = number.format(counts.errors);
            document.getElementById('sync-notes').hidden = !banner.notes?.length;
            document.getElementById('sync-zero').hidden = !banner.unlock_note;
            document.getElementById('sync-zero').textContent = banner.unlock_note;
            updateReasons(banner.notes || []);
        }
        async function poll() {
            try {
                const response = await fetch('/api/sync', { cache: 'no-store', credentials: 'same-origin' });
                if (response.redirected) {
                    return;
                }
                if (!response.ok) {
                    throw Error('Sync status unavailable');
                }
                const status = await response.json();
                sync.dataset.running = String(status.running);
                document.getElementById('sync-button').disabled = status.running;
                const banner = status.banner;
                sync.dataset.tone = banner.tone;
                const message = document.getElementById('sync-message');
                if (message.textContent !== banner.title) {
                    message.textContent = banner.title;
                }
                document.getElementById('sync-count').textContent = banner.subtitle;
                document.getElementById('sync-percent').textContent = banner.percent;
                updateBar(status);
                updateDetails(banner);
                document.getElementById('last-sync').textContent = 'Last sync ' + status.last_label;
                document.getElementById('next-sync').textContent = 'Next sync ' + status.next_label;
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
                } else {
                    wasRunning = status.running;
                }
            } catch (_) {}
            setTimeout(poll, 3000);
        }
        poll();
    }
})();
