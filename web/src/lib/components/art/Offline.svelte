<script lang="ts">
  // The server cannot be reached.
  // Spot illustration (96 box): strokes follow the text colour, fills the theme tokens.
  let { class: klass = 'size-24' }: { class?: string } = $props();
</script>

<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 96 96" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" class={klass}>
  <circle cx="48" cy="48" r="40" fill="var(--accent)" stroke="none" />
  <path d="M21 39a39 39 0 0 1 54 0" opacity=".35" stroke-dasharray="3 5" />
  <path d="M30 48a26 26 0 0 1 36 0" opacity=".6" />
  <path d="M39 57a13 13 0 0 1 18 0" />
  <circle cx="48" cy="66" r="2.5" fill="currentColor" stroke="none" />
  <circle cx="70" cy="66" r="10" fill="var(--card)" stroke="var(--primary)" />
  <path d="M70 61v6M70 71h.01" stroke="var(--primary)" stroke-width="2.5" />
</svg>
