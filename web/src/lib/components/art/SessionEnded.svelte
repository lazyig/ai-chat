<script lang="ts">
  // A browser session closed by the link owner.
  // Spot illustration (96 box): strokes follow the text colour, fills the theme tokens.
  let { class: klass = 'size-24' }: { class?: string } = $props();
</script>

<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 96 96" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" class={klass}>
  <circle cx="48" cy="48" r="40" fill="var(--accent)" stroke="none" />
  <rect x="18" y="24" width="60" height="46" rx="6" fill="var(--card)" />
  <path d="M18 35h60" />
  <circle cx="25" cy="29.5" r="1.2" fill="currentColor" stroke="none" />
  <circle cx="30" cy="29.5" r="1.2" fill="currentColor" stroke="none" />
  <circle cx="44" cy="47" r="5" />
  <path d="M33 62a11 11 0 0 1 22 0" />
  <circle cx="72" cy="66" r="10" fill="var(--card)" stroke="var(--danger)" />
  <path d="M68.5 62.5l7 7M75.5 62.5l-7 7" stroke="var(--danger)" stroke-width="2.5" />
</svg>
