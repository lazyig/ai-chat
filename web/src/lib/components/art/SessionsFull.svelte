<script lang="ts">
  // No seat left: the link reached its session limit.
  // Spot illustration (96 box): strokes follow the text colour, fills the theme tokens.
  let { class: klass = 'size-24' }: { class?: string } = $props();
</script>

<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 96 96" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" class={klass}>
  <circle cx="48" cy="48" r="40" fill="var(--accent)" stroke="none" />
  <circle cx="27" cy="42" r="6" fill="var(--card)" />
  <path d="M16 64a11 11 0 0 1 22 0z" fill="var(--card)" />
  <circle cx="69" cy="42" r="6" fill="var(--card)" />
  <path d="M58 64a11 11 0 0 1 22 0z" fill="var(--card)" />
  <circle cx="48" cy="39" r="8" fill="var(--card)" />
  <path d="M32 68a16 16 0 0 1 32 0z" fill="var(--card)" />
  <circle cx="72" cy="23" r="9" fill="var(--primary)" stroke="none" />
  <path d="M68 23h8" stroke="var(--primary-foreground)" stroke-width="2.5" />
</svg>
