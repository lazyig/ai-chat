// Share links (/s/{lid}#{secret}): the first script of the page. Moves the
// link secret from the URL fragment into memory and erases it from the URL
// and the current history entry before anything else runs (design 1.4), so
// later scripts, error reports and the history never see it. GuestApp reads
// window.__aichatShareSecret once and deletes it. A file (not inline) so the
// CSP needs no 'unsafe-inline'.
//
// The link pasted into a tab already on /s/{lid} is a same-document fragment
// navigation (no reload): it is captured and erased the same way, and the
// guest app is told through the 'aichat:share-secret' event.
(function () {
  function capture() {
    try {
      var path = location.pathname;
      if (path.slice(0, 3) !== '/s/') return false;
      var href = location.href;
      var at = href.indexOf('#');
      if (at < 0) return false;
      var secret = href.slice(at + 1);
      if (secret) window.__aichatShareSecret = secret;
      history.replaceState(null, '', path + location.search);
      return !!secret;
    } catch (e) {
      return false; /* never block the page */
    }
  }
  capture();
  window.addEventListener('hashchange', function () {
    if (capture()) window.dispatchEvent(new Event('aichat:share-secret'));
  });
})();
