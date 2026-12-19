<script lang="ts" module>
  export type LinkAction = { kind: 'revoke' | 'rotate' | 'delete'; link: import('./types').Link };
</script>

<script lang="ts">
  // Confirmations of the irreversible link actions: revoke (O13), rotate
  // (O14, optionally ending the sessions) and delete (O15).
  import Dialog from '../components/ui/Dialog.svelte';
  import Button from '../components/ui/Button.svelte';
  import { shareApi } from './api';
  import { ui } from '../state/ui.svelte';
  import { AuthError } from '../api';
  import { errText } from '../errors';
  import type { Link } from './types';

  let {
    action = $bindable(null),
    onDone,
  }: {
    action?: LinkAction | null;
    /** The changed link; `sharePath` after a rotate (shown once by the caller). */
    onDone: (link: Link, sharePath?: string | null) => void;
  } = $props();

  let open = $state(false);
  let endSessions = $state(false);
  let busy = $state(false);
  $effect(() => {
    if (action) {
      endSessions = false;
      open = true;
    }
  });
  $effect(() => {
    if (!open && action && !busy) action = null;
  });

  const name = $derived(action ? action.link.label || action.link.public_id : '');
  const text = $derived.by(() => {
    switch (action?.kind) {
      case 'revoke':
        return {
          title: '링크를 폐기할까요?',
          body: `"${name}" 링크를 더 이상 열 수 없게 되고, 진행 중인 응답도 곧 중단됩니다. 폐기는 되돌릴 수 없습니다. 게스트 대화는 보존 기간 동안 읽기 전용으로 볼 수 있습니다.`,
          ok: '폐기',
        };
      case 'rotate':
        return {
          title: '새 주소를 발급할까요?',
          body: `"${name}" 링크의 이전 주소는 바로 쓸 수 없게 됩니다. 새 주소는 한 번만 표시됩니다. 정책과 사용량은 그대로입니다.`,
          ok: '재발급',
        };
      case 'delete':
        return {
          title: '링크를 삭제할까요?',
          body: `"${name}" 링크와 모든 게스트 대화, 첨부, 사용 기록이 삭제됩니다. 삭제는 되돌릴 수 없습니다.`,
          ok: '삭제',
        };
      default:
        return { title: '', body: '', ok: '' };
    }
  });

  async function confirm() {
    const a = action;
    if (!a || busy) return;
    busy = true;
    try {
      if (a.kind === 'revoke') {
        const l = await shareApi.revoke(a.link.id);
        ui.toast('링크를 폐기했습니다');
        onDone(l);
      } else if (a.kind === 'rotate') {
        const r = await shareApi.rotate(a.link.id, endSessions);
        onDone(r.link, r.share_path);
      } else {
        const l = await shareApi.deleteLink(a.link.id);
        ui.toast('링크를 삭제하는 중입니다');
        onDone(l);
      }
      open = false;
    } catch (e) {
      if (!(e instanceof AuthError)) ui.showError(`${text.ok} 실패: ${errText(e)}`);
    } finally {
      busy = false;
      if (!open) action = null;
    }
  }
</script>

<Dialog bind:open title={text.title} description={text.body} initialFocus="[data-cancel]">
  {#if action?.kind === 'rotate'}
    <label class="flex items-start gap-2 text-sm">
      <input type="checkbox" class="mt-1" bind:checked={endSessions} data-end-sessions />
      <span>
        기존 세션도 모두 종료
        <span class="block text-xs text-muted-foreground">끄면 이미 연 사람은 계속 쓸 수 있습니다. 주소가 새어 나갔다면 켜세요.</span>
      </span>
    </label>
  {:else}
    <div></div>
  {/if}
  {#snippet footer()}
    <Button variant="ghost" data-cancel onclick={() => (open = false)}>취소</Button>
    <Button variant={action?.kind === 'rotate' ? 'default' : 'destructive'} disabled={busy} onclick={confirm} data-confirm>{text.ok}</Button>
  {/snippet}
</Dialog>
