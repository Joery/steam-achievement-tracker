'use strict';
(() => {
    document.querySelectorAll('[data-open]').forEach(button => button.addEventListener('click', () => document.getElementById(button.dataset.open)?.showModal()));
    document.querySelectorAll('[data-rename-id]').forEach(button => {
        button.addEventListener('click', () => {
            document.getElementById('rename-id').value = button.dataset.renameId;
            document.getElementById('rename-name').value = button.dataset.renameName;
            document.getElementById('rename').showModal();
        });
    });
    document.querySelectorAll('[data-close]').forEach(button => button.addEventListener('click', () => button.closest('dialog')?.close()));
    document.querySelectorAll('dialog').forEach(dialog => dialog.addEventListener('click', event => {
        if (event.target === dialog) {
            const r = dialog.getBoundingClientRect();
            if (event.clientX < r.left || event.clientX > r.right || event.clientY < r.top || event.clientY > r.bottom) {
                dialog.close();
            }
        }
    }));
})();
