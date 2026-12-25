// refresh.js: a page that refreshes itself (data-refresh on <main>, in seconds) gets its new <main>
// swapped in from data-url, so it neither flashes nor jumps, and it stays on the screen while Tower
// does not answer, until it does again. Without scripts a page with no form or panel (page.Bare) is
// reloaded by its meta refresh instead.
(() => {
  const main = () => document.querySelector('main');
  // A confirmation left open in a panel that was closed is not on the screen, and holds nothing.
  const open = CSS.supports('selector(:popover-open)') ?
    ':popover-open,details[open]:not([popover]:not(:popover-open) *)' : 'details[open]';
  let timer, asking, silent; // silent: since when Tower has not answered

  // held: a swap now would take away what the user is reading, typing, selecting, or is tapping or
  // has just tapped.
  const held = () => document.hidden || document.documentElement.classList.contains('busy') ||
    main().querySelector(open) !== null || main().querySelector(':active') !== null || !getSelection().isCollapsed ||
    document.activeElement?.matches('main input,main select,main textarea');

  const again = (ms) => {
    clearTimeout(timer);
    timer = setTimeout(tick, ms);
  };

  const unanswered = () => {
    silent ??= Date.now();
    const m = main(), s = Math.round((Date.now() - silent) / 1000);
    if (!m.classList.contains('stale')) {
      m.classList.add('stale');
      const p = document.createElement('p');
      p.className = 'banner silent';
      const first = m.querySelector(':scope>.banner'); // what Tower is doing stays on top
      first ? first.after(p) : m.prepend(p);
    }
    m.querySelector('.silent').textContent = 'No answer from Tower' +
      (s < 1 ? '' : ' for ' + (s < 120 ? s + ' s' : Math.floor(s / 60) + ' min')) + '; trying again.';
    again(s < 600 ? 5000 : 60000);
  };

  const style = (doc) => doc.querySelector('link[rel=stylesheet]')?.getAttribute('href');

  // tips are the tips (.info) on the row e is in, in m: a VM's or a pool's by its name, the host's own.
  // A tip's words change from one refresh to the next, so its place on its row is what finds it again.
  const row = (e) => {
    const r = e.closest('li,section');
    return r?.querySelector('.name')?.firstChild.textContent ?? r?.className;
  };
  const tips = (m, e) => [...m.querySelectorAll('.info')].filter((t) => row(t) === row(e));

  // swap puts the new main in the old one's place, the keyboard's focus on the button it was on. A
  // tip shows while it has the focus, and keeps it too: it stays open for who reads it, and a tip
  // left open does not stop the page from refreshing.
  const swap = (doc, page) => {
    const at = document.activeElement?.closest('main *');
    const same = at && ([...page.querySelectorAll('a,button,summary')].find((e) => e.outerHTML === at.outerHTML) ??
      tips(page, at)[tips(main(), at).indexOf(at)]);
    document.title = doc.title;
    main().replaceWith(page);
    same?.focus({preventScroll: true});
    if (page.dataset.refresh) again(page.dataset.refresh * 1000);
  };

  const tick = async () => {
    if (asking) return;
    if (held()) return again(1000);
    asking = true;
    const url = main().dataset.url;
    let doc;
    try {
      const res = await fetch(url, {redirect: 'manual', cache: 'no-store', signal: AbortSignal.timeout(10000)});
      if (res.type === 'opaqueredirect') return location.replace(url); // signed out: the page itself goes to the sign-in
      if (res.ok) doc = new DOMParser().parseFromString(await res.text(), 'text/html');
    } catch {
      // no answer
    } finally {
      asking = false;
    }
    const page = doc?.querySelector('main');
    if (!page) return unanswered();
    if (held()) return again(1000);
    if (style(doc) !== style(document)) return location.replace(url); // another towerui, with its own style and scripts
    silent = undefined;
    swap(doc, page);
  };

  if (!main()?.dataset.refresh) return;
  // The page's address becomes the one it asks for: a reload by hand then neither shows a message
  // again nor sends again the form the page answered (a restart).
  history.replaceState(null, '', main().dataset.url);
  document.addEventListener('visibilitychange', () => { if (!document.hidden && main().dataset.refresh) again(0); });
  again(main().dataset.refresh * 1000);
})();
