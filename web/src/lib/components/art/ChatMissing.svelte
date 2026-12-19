<script lang="ts">
  // A conversation that does not exist (deleted or wrong address).
  // Spot illustration (96 box): strokes follow the text colour, fills the theme tokens.
  let { class: klass = 'size-24' }: { class?: string } = $props();
</script>

<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 96 96" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" class={klass}>
  <circle cx="48" cy="48" r="40" fill="var(--accent)" stroke="none" />
  <path d="M28 22h40a8 8 0 0 1 8 8v24a8 8 0 0 1-8 8H42L30 72V62h-2a8 8 0 0 1-8-8V30a8 8 0 0 1 8-8z" fill="var(--card)" stroke-dasharray="5 5" />
  <g transform="translate(30 24) scale(1.5)" stroke="var(--primary)" stroke-width="1.67">
  <path d="M9.09 9a3 3 0 0 1 5.83 1c0 2-3 3-3 3" />
  <path d="M12 17h.01" />
  </g>
  <path d="M77 65l1.2 3.8 3.8 1.2-3.8 1.2-1.2 3.8-1.2-3.8-3.8-1.2 3.8-1.2z" fill="var(--primary)" stroke="none" />
  <circle cx="17" cy="76" r="1.5" opacity=".5" />
</svg>
