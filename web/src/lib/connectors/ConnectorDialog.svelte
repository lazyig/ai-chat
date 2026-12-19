<script lang="ts">
  // Adds or edits a connector. "자동" tries the server without credentials
  // and goes to its login page if it asks for one.
  import Plus from '@lucide/svelte/icons/plus';
  import X from '@lucide/svelte/icons/x';
  import Button from '../components/ui/Button.svelte';
  import Dialog from '../components/ui/Dialog.svelte';
  import { AuthError } from '../api';
  import { connectors } from '../state/connectors.svelte';
  import { connectorApi, connectorErrText, type Connector, type ConnectorInput } from './api';

  let {
    open = $bindable(false),
    target = null,
    onSaved,
  }: {
    open?: boolean;
    /** The connector to edit (null: add one). */
    target?: Connector | null;
    /** Saved; `connect`: it should be contacted now. */
    onSaved: (c: Connector, connect: boolean) => void;
  } = $props();

  type Auth = 'auto' | 'headers' | 'client';
  let name = $state('');
  let url = $state('');
  let description = $state('');
  let auth = $state<Auth>('auto');
  let headers = $state<{ name: string; value: string }[]>([]);
  let clientId = $state('');
  let clientSecret = $state('');
  let error = $state('');
  let saving = $state(false);

  const authOf = (c: Connector | null): Auth => (c?.auth_type === 'headers' ? 'headers' : c?.client_id ? 'client' : 'auto');

  $effect(() => {
    if (!open) return;
    name = target?.name ?? '';
    url = target?.url ?? '';
    description = target?.description ?? '';
    auth = authOf(target);
    headers = [{ name: target?.header_names[0] ?? 'Authorization', value: '' }];
    clientId = target?.client_id ?? '';
    clientSecret = '';
    error = '';
  });

  /** Entered header values (empty: keep the stored ones when editing). */
  const entered = $derived(headers.filter((h) => h.name.trim() && h.value.trim()));

  /** The connector's name when none is given: the service's domain. */
  function nameFromURL(u: string): string {
    try {
      return new URL(u).hostname.replace(/^(www|mcp|api)\./, '');
    } catch {
      return '';
    }
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (saving) return;
    const u = url.trim();
    if (!/^https?:\/\/\S+$/i.test(u)) {
      error = '서버 주소는 https:// 로 시작해야 합니다';
      return;
    }
    const input: ConnectorInput = { name: name.trim() || nameFromURL(u), url: u, description: description.trim() };
    const was = authOf(target);
    const moved = !!target && target.url !== u;
    if (auth === 'headers') {
      input.auth_type = 'headers';
      if (entered.length) input.headers = Object.fromEntries(entered.map((h) => [h.name.trim(), h.value.trim()]));
      else if (!target || was !== 'headers') {
        error = '헤더 값을 입력해 주세요';
        return;
      }
    } else if (auth === 'client') {
      if (!clientId.trim()) {
        error = '클라이언트 ID를 입력해 주세요';
        return;
      }
      input.auth_type = 'oauth';
      if (clientId.trim() !== target?.client_id || clientSecret.trim()) {
        input.client_id = clientId.trim();
        input.client_secret = clientSecret.trim();
      }
    } else if (!target || was !== 'auto') {
      input.auth_type = 'none';
    }
    saving = true;
    error = '';
    try {
      const c = target ? await connectorApi.update(target.id, input) : await connectorApi.create(input);
      connectors.put(c);
      open = false;
      onSaved(c, !target || moved || was !== auth || !!input.headers || !!input.client_id);
    } catch (err) {
      if (!(err instanceof AuthError)) error = connectorErrText(err);
    } finally {
      saving = false;
    }
  }

  const field = 'h-9 w-full rounded-lg border border-border bg-background px-3 text-sm outline-none focus-visible:ring-2 focus-visible:ring-ring';
</script>

<Dialog bind:open title={target ? '커넥터 수정' : '커넥터 추가'} description={target ? '' : '원격 MCP 서버의 주소를 입력하세요. 로그인이 필요한 서비스면 로그인 화면으로 이동합니다.'} initialFocus="[data-connector-url]">
  {#snippet children()}
    <form id="connector-form" class="space-y-3" onsubmit={submit} autocomplete="off">
      <label class="block">
        <span class="mb-1 block text-sm font-medium">서버 주소</span>
        <input class={field} type="text" inputmode="url" placeholder="https://mcp.example.com/mcp" spellcheck="false" data-connector-url bind:value={url} />
        {#if target && url.trim() !== target.url}<span class="mt-1 block text-xs text-muted-foreground">주소를 바꾸면 도구별 권한이 초기화되고, 다른 서버로 바꾸면 저장된 인증 정보도 지워집니다.</span>{/if}
      </label>
      <label class="block">
        <span class="mb-1 block text-sm font-medium">이름 <span class="font-normal text-muted-foreground">(선택)</span></span>
        <input class={field} type="text" maxlength="80" placeholder={nameFromURL(url.trim()) || '예: Notion'} data-connector-name bind:value={name} />
      </label>
      <label class="block">
        <span class="mb-1 block text-sm font-medium">설명 <span class="font-normal text-muted-foreground">(선택)</span></span>
        <input class={field} type="text" maxlength="1000" placeholder="모델이 언제 이 커넥터를 쓸지 알려 줍니다" bind:value={description} />
      </label>
      <label class="block">
        <span class="mb-1 block text-sm font-medium">인증</span>
        <select class={field} data-connector-auth bind:value={auth}>
          <option value="auto">자동 (필요하면 로그인)</option>
          <option value="headers" disabled={!connectors.secrets}>API 키 (HTTP 헤더)</option>
          <option value="client" disabled={!connectors.secrets}>OAuth 클라이언트 직접 입력</option>
        </select>
      </label>
      {#if !connectors.secrets}
        <p class="rounded-lg bg-muted px-2.5 py-1.5 text-xs text-muted-foreground" data-no-key>
          서버에 MCP_ENCRYPTION_KEY가 설정되지 않아, 인증이 필요 없는 서버만 연결할 수 있습니다.
        </p>
      {/if}
      {#if auth === 'headers'}
        <div class="space-y-2">
          {#each headers as h, k (k)}
            <div class="flex gap-2">
              <input class="{field} max-w-40" aria-label="헤더 이름" placeholder="Authorization" spellcheck="false" bind:value={h.name} />
              <input class={field} type="password" autocomplete="new-password" aria-label="헤더 값" placeholder={target?.header_names.includes(h.name) ? '저장됨 (바꿀 때만 입력)' : 'Bearer …'} data-header-value bind:value={h.value} />
              {#if headers.length > 1}
                <Button variant="ghost" size="icon-sm" aria-label="헤더 삭제" onclick={() => (headers = headers.filter((_, j) => j !== k))}><X class="size-4" /></Button>
              {/if}
            </div>
          {/each}
          <button type="button" class="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground" onclick={() => (headers = [...headers, { name: '', value: '' }])}>
            <Plus class="size-3.5" /> 헤더 추가
          </button>
          {#if target && target.header_names.length > 1}<p class="text-xs text-muted-foreground">값을 입력하면 저장된 헤더({target.header_names.join(', ')}) 전체를 바꿉니다.</p>{/if}
        </div>
      {:else if auth === 'client'}
        <div class="space-y-2">
          <p class="text-xs text-muted-foreground">서비스에 등록할 리디렉션 주소: <code class="break-all">{location.origin}/connectors/callback</code></p>
          <input class={field} type="text" aria-label="클라이언트 ID" placeholder="클라이언트 ID" spellcheck="false" bind:value={clientId} />
          <input class={field} type="password" autocomplete="new-password" aria-label="클라이언트 보안 비밀" placeholder="클라이언트 보안 비밀 (없으면 비워 두기)" bind:value={clientSecret} />
        </div>
      {/if}
      {#if error}<p class="text-sm text-danger" role="alert" data-connector-error>{error}</p>{/if}
      <p class="text-xs text-muted-foreground">믿을 수 있는 서버만 연결하세요. 모델이 대화 내용을 도구의 입력으로 보낼 수 있습니다.</p>
    </form>
  {/snippet}
  {#snippet footer()}
    <Button variant="ghost" onclick={() => (open = false)}>취소</Button>
    <Button type="submit" form="connector-form" disabled={saving} data-connector-save>{saving ? '저장 중…' : target ? '저장' : '연결'}</Button>
  {/snippet}
</Dialog>
