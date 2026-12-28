'use strict';
(() => {
    const root = document.documentElement;
    let preference = null;
    try {
        preference = localStorage.getItem('sat-theme');
    } catch (_) {}
    root.dataset.bsTheme = preference || (window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark');
    const themeToggle = document.getElementById('theme-toggle');
    function updateThemeLabel() {
        if (!themeToggle) {
            return;
        }
        const label = root.dataset.bsTheme === 'dark' ? 'Light mode' : 'Dark mode';
        themeToggle.dataset.tooltip = label;
        themeToggle.setAttribute('aria-label', label);
    }
    updateThemeLabel();
    themeToggle?.addEventListener('click', () => {
        root.dataset.bsTheme = root.dataset.bsTheme === 'dark' ? 'light' : 'dark';
        try {
            localStorage.setItem('sat-theme', root.dataset.bsTheme);
        } catch (_) {}
        updateThemeLabel();
    });
})();
