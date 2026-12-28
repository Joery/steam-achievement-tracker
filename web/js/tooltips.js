'use strict';
(() => {
    const tip = document.createElement('div');
    tip.id = 'sat-tooltip';
    tip.setAttribute('role', 'tooltip');
    let active = null;
    let timer;
    function hide() {
        clearTimeout(timer);
        if (!active) {
            return;
        }
        const ids = (active.getAttribute('aria-describedby') || '').split(' ').filter(id => id && id !== tip.id);
        if (ids.length) {
            active.setAttribute('aria-describedby', ids.join(' '));
        } else {
            active.removeAttribute('aria-describedby');
        }
        observer.disconnect();
        active = null;
        tip.remove();
    }
    function position() {
        const rect = active.getBoundingClientRect();
        const centre = rect.left + (rect.width - tip.offsetWidth) / 2;
        const above = rect.top - tip.offsetHeight - 7;
        const below = Math.min(rect.bottom + 7, innerHeight - tip.offsetHeight - 8);
        tip.style.left = Math.max(8, Math.min(centre, document.documentElement.clientWidth - tip.offsetWidth - 8)) + 'px';
        tip.style.top = Math.max(8, above >= 8 ? above : below) + 'px';
    }
    function show(target) {
        if (!target?.dataset.tooltip) {
            return;
        }
        hide();
        active = target;
        tip.textContent = target.dataset.tooltip;
        (target.closest('dialog') || document.body).append(tip);
        const description = target.getAttribute('aria-describedby') || '';
        target.setAttribute('aria-describedby', (description + ' ' + tip.id).trim());
        position();
        observer.observe(target, { attributes: true, attributeFilter: ['data-tooltip', 'hidden'] });
    }
    const trigger = event => event.target.closest('[data-tooltip]');
    document.addEventListener('pointerover', event => {
        if (event.pointerType !== 'mouse') {
            return;
        }
        const target = trigger(event);
        if (event.target === tip || target === active) {
            clearTimeout(timer);
        } else if (target) {
            show(target);
        }
    });
    document.addEventListener('pointerout', event => {
        if (event.pointerType === 'mouse' && active && (trigger(event) === active || event.target === tip)) {
            clearTimeout(timer);
            timer = setTimeout(hide, 180);
        }
    });
    document.addEventListener('focusin', event => {
        if (event.target.matches(':focus-visible')) {
            show(trigger(event));
        }
    });
    document.addEventListener('focusout', event => {
        if (trigger(event) === active) {
            hide();
        }
    });
    document.addEventListener('pointerdown', event => {
        if (event.target !== tip && trigger(event) !== active) {
            hide();
        }
    }, true);
    document.addEventListener('click', event => {
        const target = trigger(event);
        if (target?.hasAttribute('data-hint')) {
            if (active === target && event.detail && event.pointerType !== 'mouse') {
                hide();
            } else {
                show(target);
            }
        } else if (event.target !== tip) {
            hide();
        }
    });
    document.addEventListener('keydown', event => {
        if (event.key === 'Escape' && active) {
            event.preventDefault();
            hide();
        }
    });
    document.addEventListener('close', hide, true);
    document.addEventListener('scroll', hide, true);
    window.addEventListener('resize', hide);
    const observer = new MutationObserver(() => {
        if (!active) {
            return;
        }
        if (!active.getClientRects().length || !active.dataset.tooltip) {
            hide();
        } else {
            tip.textContent = active.dataset.tooltip;
            position();
        }
    });
})();
