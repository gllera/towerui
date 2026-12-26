// busy.js: a tap shows at once that it was taken, until the next page is here. The link or button
// is marked (.pending, aria-busy) and <html> gets .busy, which style.css draws; a form that was
// sent is not sent twice. Pages and actions work the same without it.
(() => {
  const root = document.documentElement;
  let timer;

  const clear = () => {
    clearTimeout(timer);
    root.classList.remove('busy');
    for (const e of document.querySelectorAll('.pending')) e.classList.remove('pending');
    for (const e of document.querySelectorAll('[aria-busy]')) e.removeAttribute('aria-busy');
  };

  // A load that never ends (the user stopped it, the network went) must not leave a form that
  // cannot be sent again, so the marks go after a minute.
  const busy = () => {
    root.classList.add('busy');
    clearTimeout(timer);
    timer = setTimeout(clear, 60000);
  };

  document.addEventListener('click', (e) => {
    const a = e.target.closest('a[href]');
    if (!a || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    if (a.target || a.hasAttribute('download') || a.origin !== location.origin) return;
    if (a.hash && a.pathname === location.pathname && a.search === location.search) return; // a jump in this page
    for (const p of document.querySelectorAll('.pending')) p.classList.remove('pending');
    a.classList.add('pending');
    busy();
  });

  // After the browser's own validation of the form. The button is never disabled: a disabled one
  // drops its name and value from what is sent.
  document.addEventListener('submit', (e) => {
    if (e.defaultPrevented) return;
    if (e.target.hasAttribute('aria-busy')) {
      e.preventDefault();
      return;
    }
    e.target.setAttribute('aria-busy', 'true');
    e.submitter?.setAttribute('aria-busy', 'true');
    busy();
  });

  document.addEventListener('keydown', (e) => { if (e.key === 'Escape') clear(); }); // it stops a load
  window.addEventListener('pageshow', (e) => { if (e.persisted) clear(); }); // back, with the marks it left with
  document.addEventListener('touchstart', () => {}, {passive: true}); // iOS shows :active only to a page that listens
})();
