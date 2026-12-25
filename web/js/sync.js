'use strict';
(() => {
    const sync = document.getElementById('sync-strip');
    if (sync) {
        let wasRunning = sync.dataset.running === 'true';
        const initialArtworkRevision = Number(sync.dataset.artworkRevision || 0);
        async function poll() {
            try {
                const response = await fetch('/api/sync', { cache: 'no-store', credentials: 'same-origin' });
                if (response.redirected)
                    return;
                if (!response.ok)
                    throw Error('Sync status unavailable');
                const status = await response.json();
                sync.dataset.running = String(status.running);
                document.getElementById('sync-button').disabled = status.running;
                const banner = status.banner;
                sync.dataset.tone = banner.tone;
                const message = document.getElementById('sync-message');
                if (message.textContent !== banner.title)
                    message.textContent = banner.title;
                document.getElementById('sync-count').textContent = banner.subtitle;
                document.getElementById('sync-percent').textContent = banner.percent;
                const bar = document.getElementById('sync-progress');
                bar.hidden = !banner.preparing && !banner.counts.total;
                bar.max = banner.counts.total || 1;
                if (banner.preparing)
                    bar.removeAttribute('value');
                else
                    bar.value = banner.counts.done;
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
