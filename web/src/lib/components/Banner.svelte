<script lang="ts">
  // Persistent top banner for states that need a reload: an expired proxy
  // session (auth first: a reload then goes through the login) or a new
  // deployment whose lazy chunks replaced ours.
  import RotateCw from '@lucide/svelte/icons/rotate-cw';
  import { ui } from '../state/ui.svelte';

  const banner = $derived(
    ui.authExpired
      ? { text: '세션이 만료되었습니다', note: '작성 중인 내용은 이 브라우저에 보관됩니다', action: '다시 로그인' }
      : ui.updateAvailable
        ? { text: '새 버전이 있습니다', note: '', action: '새로고침' }
        : null,
  );
</script>

{#if banner}
  <div
    role="alert"
    data-solid
    class="flex shrink-0 items-center justify-center gap-2 bg-primary px-4 pt-[max(0.5rem,env(safe-area-inset-top))] pb-2 text-sm text-primary-foreground"
  >
    <span>{banner.text}{#if banner.note}<span class="hidden sm:inline">{` (${banner.note})`}</span>{/if}</span>
    <span aria-hidden="true">·</span>
    <button
      type="button"
      class="relative inline-flex items-center gap-1 font-semibold underline underline-offset-2 pointer-coarse:after:absolute pointer-coarse:after:-inset-x-2 pointer-coarse:after:-inset-y-3"
      data-tooltip={ui.authExpired ? '작성 중인 내용을 저장하고 페이지를 새로 고쳐 다시 로그인합니다' : '새 버전을 불러옵니다'}
      data-tooltip-side="bottom"
      onclick={() => (ui.authExpired ? ui.relogin() : location.reload())}
    >
      <RotateCw class="size-3.5" />
      {banner.action}
    </button>
  </div>
{/if}
