'use strict';
(() => {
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
                    if (!document.execCommand('copy')) {
                        throw Error('Copy failed');
                    }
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
})();
