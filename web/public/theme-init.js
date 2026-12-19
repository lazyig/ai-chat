// Apply the saved theme before first paint to avoid a flash (see src/lib/state/theme.svelte.ts).
(function () {
  var t = 'system';
  try {
    t = localStorage.getItem('theme') || 'system';
  } catch (e) {}
  var dark = t === 'dark' || (t === 'system' && window.matchMedia('(prefers-color-scheme: dark)').matches);
  if (dark) document.documentElement.classList.add('dark');
  // --background of each theme (app.css).
  var meta = document.querySelector('meta[name=theme-color]');
  if (meta) meta.setAttribute('content', dark ? '#262624' : '#faf9f5');
})();
