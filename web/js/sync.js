'use strict';
(() => {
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
