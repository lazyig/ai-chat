<script lang="ts">
  // The end of a share link page (design 8.1): the link or session is not
  // usable (unknown, expired, revoked, sharing off, session gone) or is
  // waiting for a retry. Plain explanation only: never a login, never the
  // owner app. In the Android app the person signs in with their Google
  // account instead: the end pages offer the app's own sign-in.
  import LinkArt, { type LinkArtKind } from './art/LinkArt.svelte';
  import SessionEnded from './art/SessionEnded.svelte';
  import SessionsFull from './art/SessionsFull.svelte';
  import SessionLeft from './art/SessionLeft.svelte';
  import RateLimited from './art/RateLimited.svelte';
  import Offline from './art/Offline.svelte';
  import ThemeToggle from './ThemeToggle.svelte';
  import Button from './ui/Button.svelte';
  import { appNavigate, formatWait, mode, rateLimitCause, type TerminalCode } from '../mode.svelte';

  let {
    code,
    detail = {},
    retryIn = 0,
    error = '',
    scope = '',
    onRetry,
  }: {
    /** Terminal code, or 'retry' (rate limited) / 'error' (network). */
    code: TerminalCode | 'retry' | 'error';
    detail?: Record<string, unknown>;
    /** Seconds until a retry is allowed ('retry'). */
    retryIn?: number;
    error?: string;
    /** detail.scope of the rate limit ('retry'). */
    scope?: string;
    onRetry?: () => void;
  } = $props();

  function when(v: unknown): string {
    if (typeof v !== 'string') return '';
    const d = new Date(v);
    return Number.isNaN(d.getTime()) ? '' : d.toLocaleString('ko-KR', { dateStyle: 'long', timeStyle: 'short' });
  }

  /** `art`: a component, or the LinkArt state of the link. */
  type Screen = { art: typeof Offline | LinkArtKind; title: string; body: string };
  /** App wording (an app user signs in; there is no link to reopen). */
  const appScreen = $derived.by<Screen | null>(() => {
    if (!mode.app) return null;
    switch (code) {
      case 'guest_session_required':
        return { art: 'reopen', title: '다시 로그인해 주세요', body: '로그인이 만료되었거나 이 기기에서 로그아웃되었습니다.' };
      case 'left':
        return { art: SessionLeft, title: '로그아웃했습니다', body: '다시 로그인하면 지금까지의 대화가 그대로 보입니다.' };
      case 'session_revoked':
      case 'link_revoked':
        return { art: 'revoked', title: '사용이 중지되었습니다', body: '관리자가 이 계정의 사용을 중지했습니다. 필요하면 관리자에게 문의하세요.' };
      case 'link_expired':
        return { art: 'expired', title: '사용 기간이 끝났습니다', body: '이 계정의 사용 기간이 끝났습니다. 필요하면 관리자에게 문의하세요.' };
    }
    return null;
  });
  /** The app's sign-in is offered (not while waiting for a retry). */
  const appSignIn = $derived(mode.app && code !== 'retry' && code !== 'error');

  const screen = $derived.by<Screen>(() => {
    if (appScreen) return appScreen;
    switch (code) {
      case 'link_expired': {
        const at = when(detail.expired_at);
        return {
          art: 'expired',
          title: '만료된 링크입니다',
          body: (at ? `이 공유 링크는 ${at}에 만료되었습니다. ` : '이 공유 링크는 만료되었습니다. ') + '링크를 보낸 사람에게 새 링크를 요청하세요.',
        };
      }
      case 'link_revoked':
        return { art: 'revoked', title: '사용이 중지된 링크입니다', body: '링크 소유자가 이 링크를 더 이상 쓸 수 없게 했습니다. 필요하면 새 링크를 요청하세요.' };
      case 'share_disabled':
        return { art: 'paused', title: '지금은 공유를 사용할 수 없습니다', body: '링크 소유자가 공유를 일시 중지했습니다. 나중에 다시 열어 보세요.' };
      case 'share_unavailable':
        return { art: 'off', title: '공유를 사용할 수 없습니다', body: '이 서버에서 공유 링크 기능을 사용할 수 없습니다.' };
      case 'session_revoked':
        return { art: SessionEnded, title: '세션이 종료되었습니다', body: '링크 소유자가 이 브라우저의 세션을 종료했습니다.' };
      case 'guest_session_required':
        return {
          art: 'reopen',
          title: '처음 받은 링크를 다시 열어 주세요',
          body: '이 브라우저에 세션이 없거나 만료되었습니다. 받은 전체 주소(# 뒤 부분 포함)로 다시 열어 주세요.',
        };
      case 'sessions_exhausted':
        return { art: SessionsFull, title: '사용자 수 한도에 도달했습니다', body: '이 링크로 더 이상 새로 시작할 수 없습니다. 링크를 보낸 사람에게 문의하세요.' };
      case 'left':
        return { art: SessionLeft, title: '공유 세션에서 나갔습니다', body: '이 브라우저에서 세션을 지웠습니다. 다시 사용하려면 받은 링크를 다시 여세요.' };
      case 'retry':
        return { art: RateLimited, title: '요청이 너무 많습니다', body: `${scope ? rateLimitCause(scope) + ' ' : ''}기다리는 시간이 끝나면 자동으로 다시 시도합니다.` };
      case 'error':
        return { art: Offline, title: '연결할 수 없습니다', body: error || '네트워크 상태를 확인한 뒤 다시 시도해 주세요.' };
      default:
        return { art: 'missing', title: '링크를 찾을 수 없습니다', body: '주소가 정확한지 확인해 주세요. 링크가 삭제되었거나 주소 일부가 빠졌을 수 있습니다.' };
    }
  });
</script>

<div class="flex h-full flex-col" data-guest-terminal={code}>
  <div class="flex justify-end pt-[max(0.75rem,env(safe-area-inset-top))] pr-[max(0.75rem,env(safe-area-inset-right))] pb-3 pl-3"><ThemeToggle /></div>
  <div
    class="flex flex-1 items-start justify-center overflow-y-auto pt-[12vh] pr-[max(1rem,env(safe-area-inset-right))] pb-[max(2rem,env(safe-area-inset-bottom))] pl-[max(1rem,env(safe-area-inset-left))]"
  >
    <div class="w-full max-w-md text-center" role="alert">
      <div class="mb-4 flex justify-center text-muted-foreground" data-guest-art>
        {#if typeof screen.art === 'string'}<LinkArt kind={screen.art} />{:else}<screen.art />{/if}
      </div>
      <h1 class="text-xl font-semibold tracking-tight break-keep">{screen.title}</h1>
      <p class="mt-2 text-sm leading-6 break-keep text-muted-foreground">{screen.body}</p>
      {#if code === 'retry' || code === 'error'}
        <div class="mt-6">
          <Button onclick={() => onRetry?.()} disabled={code === 'retry' && retryIn > 0} data-guest-retry>
            {code === 'retry' && retryIn > 0 ? `${formatWait(retryIn)} 후 다시 시도` : '다시 시도'}
          </Button>
        </div>
      {:else if appSignIn}
        <div class="mt-6">
          <Button onclick={() => appNavigate('sign-in')} data-app-sign-in>
            {code === 'session_revoked' || code === 'link_revoked' || code === 'link_expired' ? '다른 계정으로 로그인' : '다시 로그인'}
          </Button>
        </div>
      {/if}
    </div>
  </div>
</div>
