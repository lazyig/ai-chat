<script lang="ts">
  // The app mark: the four-point spark of the favicon (public/favicon.svg), in the text colour.
  let { class: klass = 'size-4' }: { class?: string } = $props();
</script>

<svg xmlns="http://www.w3.org/2000/svg" viewBox="6 6 20 20" fill="currentColor" aria-hidden="true" class={klass}>
  <path d="M16 7l2.2 6.8L25 16l-6.8 2.2L16 25l-2.2-6.8L7 16l6.8-2.2z" />
</svg>
