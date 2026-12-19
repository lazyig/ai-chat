<script lang="ts">
  // The one-time display of a share URL (after create or rotate, design
  // 8.3): the secret is in the fragment and is never shown again. The URL
  // lives only in this component's props; closing drops it.
  import { tick } from 'svelte';
  import Copy from '@lucide/svelte/icons/copy';
  import Check from '@lucide/svelte/icons/check';
  import Share from '@lucide/svelte/icons/share';
  import TriangleAlert from '@lucide/svelte/icons/triangle-alert';
  import Dialog from '../components/ui/Dialog.svelte';
  import Button from '../components/ui/Button.svelte';
  import { copyText, ui } from '../state/ui.svelte';

  let {
    url = $bindable(''),
    title = '공유 링크를 만들었습니다',
    warnings = [],
  }: {
    /** The full URL; '' closes the dialog. */
    url?: string;
    title?: string;
    warnings?: string[];
  } = $props();

  let open = $state(false);
  /** Copied or shared at least once: closing no longer asks. */
  let copied = $state(false);
  /** The "not copied yet" confirm step is showing. */
  let confirming = $state(false);
  let body: HTMLElement | undefined = $state();
  const canShare = typeof navigator !== 'undefined' && typeof navigator.share === 'function';

  $effect(() => {
    open = !!url;
    if (url) {
      copied = false;
      confirming = false;
    }
  });
  // Closing (button, Escape, backdrop) forgets the URL.
  $effect(() => {
    if (!open && url) url = '';
  });

  function done() {
    copied = true;
    confirming = false;
  }

  async function copy() {
    if (await copyText(url)) {
      done();
      ui.announce('복사됨');
    } else {
      ui.showError('복사하지 못했습니다. 주소를 직접 선택해 복사하세요.');
    }
  }

  async function share() {
    try {
      await navigator.share({ url });
      done();
    } catch (e) {
      // AbortError: the user closed the share sheet.
      if ((e as DOMException)?.name !== 'AbortError') ui.showError('공유하지 못했습니다. 주소를 복사하세요.');
    }
  }

  /** A close request before the URL left the dialog: ask first. */
  async function ask() {
    confirming = true;
    await tick();
    body?.closest('dialog')?.querySelector<HTMLElement>('[data-secret-back]')?.focus();
  }

  async function back() {
    confirming = false;
    await tick();
    body?.closest('dialog')?.querySelector<HTMLElement>('[data-copy-url]')?.focus();
  }

  function requestClose() {
    if (copied) open = false;
    else void ask();
  }

  // Until the URL is copied: Escape is handled here before the browser
  // turns it into a close request (Chromium makes a repeated `cancel`
  // without new user activation non-cancelable, so Esc, Esc, Esc closed the
  // dialog), and leaving the page asks first.
  $effect(() => {
    if (!open || copied) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.isComposing || !body?.closest('dialog')?.open) return;
      e.preventDefault();
      e.stopPropagation();
      if (confirming) void back();
      else void ask();
    };
    const onUnload = (e: BeforeUnloadEvent) => {
      e.preventDefault();
      e.returnValue = ''; // older browsers
    };
    window.addEventListener('keydown', onKey, true);
    window.addEventListener('beforeunload', onUnload);
    return () => {
      window.removeEventListener('keydown', onKey, true);
      window.removeEventListener('beforeunload', onUnload);
    };
  });

  // Dialog closes itself on Escape, a backdrop click and its X button. Until
  // the URL is copied those go through the confirm step instead: Escape via
  // the keydown listener above (a cancelled `cancel` event remains the
  // fallback for other close requests, e.g. a back gesture), the clicks via
  // a capture listener that runs before Dialog's (delegated) handlers.
  $effect(() => {
    const dlg = body?.closest('dialog');
    if (!dlg) return;
    let downOnBackdrop = false;
    const onCancel = (e: Event) => {
      if (copied || !e.cancelable) return;
      e.preventDefault();
      if (confirming) void back();
      else void ask();
    };
    const onDown = (e: PointerEvent) => (downOnBackdrop = e.target === dlg);
    const onClick = (e: MouseEvent) => {
      if (copied) return;
      const t = e.target as Element;
      const isX = !!t.closest?.('button[aria-label="닫기"]') && !body?.contains(t);
      const isBackdrop = t === dlg && downOnBackdrop;
      downOnBackdrop = false;
      if (!isX && !isBackdrop) return;
      e.preventDefault();
      e.stopPropagation();
      void ask();
    };
    dlg.addEventListener('cancel', onCancel);
    dlg.addEventListener('pointerdown', onDown, true);
    dlg.addEventListener('click', onClick, true);
    return () => {
      dlg.removeEventListener('cancel', onCancel);
      dlg.removeEventListener('pointerdown', onDown, true);
      dlg.removeEventListener('click', onClick, true);
    };
  });
</script>

<Dialog bind:open {title} initialFocus="[data-copy-url]">
  <div class="space-y-3" bind:this={body}>
    <div class="flex items-start gap-2 rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-sm text-amber-800 dark:text-amber-200" role="note">
      <TriangleAlert class="mt-0.5 size-4 shrink-0" />
      <span>이 주소는 <strong>지금 한 번만</strong> 표시됩니다. 닫으면 다시 볼 수 없습니다. 잃어버리면 재발급하세요.</span>
    </div>
    <!-- The whole URL wraps into view: the secret after # must be checkable. -->
    <div class="flex items-start gap-2 max-sm:flex-col max-sm:items-stretch">
      <textarea
        readonly
        value={url}
        rows="3"
        aria-label="공유 주소"
        class="min-h-10 min-w-0 flex-1 resize-none rounded-lg border border-input bg-background px-3 py-2 font-mono text-xs break-all outline-none [field-sizing:content] focus:border-primary"
        onfocus={(e) => e.currentTarget.select()}
        oncopy={done}
        data-secret-url
      ></textarea>
      <div class="flex shrink-0 gap-2 sm:flex-col max-sm:*:flex-1">
        <Button onclick={copy} data-copy-url aria-label="주소 복사" data-tooltip="주소 복사">
          {#if copied}<Check class="size-4" />복사됨{:else}<Copy class="size-4" />복사{/if}
        </Button>
        {#if canShare}
          <Button variant="ghost" class="border border-border" onclick={share} data-share-url aria-label="주소 공유" data-tooltip="다른 앱으로 보내기">
            <Share class="size-4" />공유…
          </Button>
        {/if}
      </div>
    </div>
    <p class="text-xs text-muted-foreground">주소 전체(# 뒤 포함)가 있어야 열 수 있습니다. 받는 사람이 주소를 다른 곳에 올리지 않도록 알려 주세요.</p>
    {#if warnings.length}
      <ul class="space-y-1 text-xs text-amber-700 dark:text-amber-300">
        {#each warnings as w, i (i)}<li>• {w}</li>{/each}
      </ul>
    {/if}
    {#if confirming}
      <p class="rounded-lg border border-danger/30 bg-danger/5 px-3 py-2 text-sm text-danger" role="alert" data-secret-confirm>
        아직 복사하지 않았습니다. 닫으면 이 주소를 다시 볼 수 없습니다.
      </p>
    {/if}
  </div>
  {#snippet footer()}
    {#if confirming}
      <Button variant="ghost" onclick={back} data-secret-back>돌아가기</Button>
      <Button variant="destructive" onclick={() => (open = false)} data-secret-discard>그래도 닫기</Button>
    {:else if copied}
      <Button onclick={() => (open = false)} data-secret-close>완료</Button>
    {:else}
      <Button variant="ghost" onclick={requestClose} data-secret-close>닫기</Button>
    {/if}
  {/snippet}
</Dialog>
