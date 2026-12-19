<script lang="ts">
  // Guest sidebar footer: the display name the link owner sees (G4) and
  // leaving the session on this device (G2; in the Android app: signing
  // out of this device, then back to the app's sign-in).
  import UserPen from '@lucide/svelte/icons/user-pen';
  import LogOut from '@lucide/svelte/icons/log-out';
  import Dialog from './ui/Dialog.svelte';
  import Button from './ui/Button.svelte';
  import { guest } from '../state/guest.svelte';
  import { appNavigate, mode } from '../mode.svelte';
  import { ui } from '../state/ui.svelte';
  import { errText } from '../errors';

  let nameOpen = $state(false);
  let leaveOpen = $state(false);
  let name = $state('');
  let saving = $state(false);

  const current = $derived(guest.session?.display_name ?? '');

  function openName() {
    name = current;
    nameOpen = true;
  }

  async function saveName(e?: SubmitEvent) {
    e?.preventDefault();
    const n = name.trim();
    saving = true;
    try {
      await guest.setDisplayName(n);
      nameOpen = false;
      ui.toast('이름을 저장했습니다');
    } catch (err) {
      ui.showError('이름을 저장하지 못했습니다: ' + errText(err));
    } finally {
      saving = false;
    }
  }

  async function leave() {
    leaveOpen = false;
    try {
      await guest.leave();
    } catch {
      /* the page ends either way */
    }
    if (mode.app) appNavigate('signed-out');
  }
</script>

<!-- On touch the bigger targets don't fit next to the theme toggle in the
     260px drawer: this row takes the full width and the footer wraps. -->
<div class="flex min-w-0 flex-1 items-center gap-2 pointer-coarse:[@media(min-height:501px)]:basis-full">
  <button
    type="button"
    class="mr-auto inline-flex h-8 min-w-0 items-center gap-2 rounded-lg px-2 text-sm text-muted-foreground hover:bg-accent hover:text-foreground pointer-coarse:h-10"
    aria-label={current ? `표시 이름: ${current}` : undefined}
    data-tooltip={current ? '표시 이름 (링크 소유자에게만 보입니다)' : '링크 소유자에게만 보입니다'}
    data-guest-name
    onclick={openName}
  >
    <UserPen class="size-4 shrink-0" />
    <span class="truncate">{current || '이름 설정'}</span>
  </button>
  <button
    type="button"
    class="inline-flex size-8 shrink-0 items-center justify-center rounded-lg text-muted-foreground hover:bg-accent hover:text-foreground pointer-coarse:size-10"
    aria-label={mode.app ? '로그아웃' : '공유 세션 나가기'}
    data-tooltip={mode.app ? '이 기기에서 로그아웃' : '이 브라우저에서 공유 세션 나가기'}
    data-guest-leave
    onclick={() => (leaveOpen = true)}
  >
    <LogOut class="size-4" />
  </button>
</div>

<Dialog bind:open={nameOpen} title="표시 이름" description="링크 소유자의 관리 화면에만 보입니다. 비워 둬도 됩니다." initialFocus="input">
  <form id="guest-name-form" onsubmit={saveName}>
    <input
      bind:value={name}
      maxlength="40"
      aria-label="표시 이름"
      placeholder="예: 홍길동"
      class="h-10 w-full rounded-lg border border-input bg-background px-3 text-sm outline-none focus:border-primary"
    />
  </form>
  {#snippet footer()}
    <Button variant="ghost" onclick={() => (nameOpen = false)}>취소</Button>
    <Button type="submit" form="guest-name-form" disabled={saving}>저장</Button>
  {/snippet}
</Dialog>

<Dialog
  bind:open={leaveOpen}
  title={mode.app ? '로그아웃할까요?' : '공유 세션에서 나갈까요?'}
  description={mode.app
    ? '이 기기에서 로그아웃합니다. 다시 로그인하면 지금까지의 대화가 그대로 보입니다.'
    : '이 브라우저에서 세션을 지웁니다. 받은 링크를 다시 열면 새 세션으로 시작하며, 지금까지의 대화는 보이지 않습니다.'}
  initialFocus="[data-cancel]"
>
  {#snippet children()}{/snippet}
  {#snippet footer()}
    <Button variant="ghost" data-cancel onclick={() => (leaveOpen = false)}>취소</Button>
    <Button variant="destructive" onclick={leave}>{mode.app ? '로그아웃' : '나가기'}</Button>
  {/snippet}
</Dialog>
