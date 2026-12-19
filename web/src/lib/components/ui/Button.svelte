<script lang="ts">
  import type { Snippet } from 'svelte';
  import type { HTMLButtonAttributes } from 'svelte/elements';

  type Variant = 'default' | 'ghost' | 'destructive';
  type Size = 'sm' | 'md' | 'icon-sm';

  let {
    variant = 'default',
    size = 'md',
    class: klass = '',
    children,
    ...rest
  }: HTMLButtonAttributes & { variant?: Variant; size?: Size; children?: Snippet } = $props();

  const variants: Record<Variant, string> = {
    default: 'bg-primary text-primary-foreground hover:opacity-90 pointer-coarse:active:opacity-80',
    ghost: 'text-foreground hover:bg-accent',
    destructive: 'bg-danger text-danger-foreground hover:opacity-90 pointer-coarse:active:opacity-80',
  };
  const sizes: Record<Size, string> = {
    // Touch: at least 40px tall hit targets.
    sm: 'h-8 px-3 text-sm gap-1.5 pointer-coarse:h-10',
    md: 'h-9 px-4 text-sm gap-2 pointer-coarse:h-10',
    'icon-sm': 'size-8 pointer-coarse:size-10',
  };
</script>

<button
  type="button"
  class="inline-flex shrink-0 items-center justify-center rounded-lg font-medium transition-colors disabled:pointer-events-none disabled:opacity-50 {variants[variant]} {sizes[size]} {klass}"
  {...rest}
>
  {@render children?.()}
</button>
