<script lang="ts">
  // Guest mode (design 8.1): bootstrap the share link session, then the same
  // chat shell as the owner app with the guest API; terminal states replace
  // everything.
  import ChatLayout from './lib/components/ChatLayout.svelte';
  import GuestTerminal from './lib/components/GuestTerminal.svelte';
  import { guest } from './lib/state/guest.svelte';
  import { chat } from './lib/state/chat.svelte';
  import { mode, rateLimitLeft } from './lib/mode.svelte';

  void guest.start();

  // A terminal state stops any generation of this page.
  $effect(() => {
    if (mode.terminal) chat.stop();
  });

  // Countdown of a rate-limited exchange.
  let now = $state(Date.now());
  $effect(() => {
    if (guest.phase !== 'retry') return;
    void guest.retryUntil; // a new countdown starts from the current time
    now = Date.now();
    const t = setInterval(() => (now = Date.now()), 1000);
    return () => clearInterval(t);
  });
  const retryIn = $derived(rateLimitLeft(guest.retryUntil, now));
</script>

{#if mode.terminal}
  <GuestTerminal code={mode.terminal} detail={mode.terminalDetail} />
{:else if guest.phase === 'retry' || guest.phase === 'error'}
  <GuestTerminal code={guest.phase} {retryIn} error={guest.error} scope={guest.retryScope} onRetry={() => guest.retry()} />
{:else if guest.phase === 'ready'}
  <ChatLayout onVisible={() => void guest.refreshQuota()} />
{:else}
  <div class="flex h-full items-center justify-center" role="status" aria-label="공유 링크를 여는 중">
    <div class="size-6 animate-spin rounded-full border-2 border-accent border-t-primary"></div>
  </div>
{/if}
