<script lang="ts">
  // Drop target for attaching files.
  // Spot illustration (96 box): strokes follow the text colour, fills the theme tokens.
  let { class: klass = 'size-24' }: { class?: string } = $props();
</script>

<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 96 96" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" class={klass}>
  <circle cx="48" cy="48" r="40" fill="var(--accent)" stroke="none" />
  <path d="M24 26v9M72 30v9M18 42v5M78 45v5" opacity=".45" />
  <path d="M36 13h16l10 10v32H36z" fill="var(--card)" />
  <path d="M52 13v10h10" />
  <path d="M49 31v14M43 40l6 6 6-6" stroke="var(--primary)" stroke-width="2.5" />
  <path d="M18 60v10a6 6 0 0 0 6 6h48a6 6 0 0 0 6-6V60" stroke-width="2.5" />
</svg>
