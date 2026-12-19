<script lang="ts">
  // The chip row of an unsent message, with warnings for types the
  // selected model does not take (sending is still allowed: the server
  // sends a visible placeholder instead), except office files that need
  // code execution: those block sending, so their note stays visible on
  // every device and offers the fix (turn code execution on, or switch to
  // a model that can take them).
  import TriangleAlert from '@lucide/svelte/icons/triangle-alert';
  import AttachmentChip from './AttachmentChip.svelte';
  import { blockingReason, NEEDS_CODE, unsupportedReason, warningSummary, type AttachmentList } from '../state/attachments.svelte';
  import { models } from '../state/models.svelte';
  import { chat } from '../state/chat.svelte';
  import { ui } from '../state/ui.svelte';
  import { mode } from '../mode.svelte';

  let { list }: { list: AttachmentList } = $props();
  const caps = $derived(models.caps(chat.selected.provider, chat.selected.model));
  // While an existing conversation loads its settings are unknown: no
  // support warnings yet (code execution would read as off), only upload
  // failures. Composer gates sending the same way.
  const ready = $derived(chat.current.ready);
  const codeExec = $derived(!!chat.settings.code_execution);
  /** Why the selected model / setting cannot use a finished chip's file ('' when it can, or not known yet). */
  const reason = (mime: string) => (ready ? unsupportedReason(mime, caps, codeExec) : '');
  // Warnings that appear later (model or code execution changed) are
  // announced politely; finished chips only, so uploads stay quiet.
  let lastWarning = '';
  $effect(() => {
    if (!ready) return;
    const w = warningSummary(list.chips.filter((c) => c.status === 'done'), caps, codeExec);
    if (w && w !== lastWarning) ui.announce(w);
    lastWarning = w;
  });
  // Touch has no tooltip for the truncated status line: failures and
  // warnings are spelled out under the row there.
  const notes = $derived(
    list.chips.flatMap((c) => {
      const failed = c.status === 'error' || c.status === 'expired';
      const text = failed ? c.error || '업로드 실패' : c.status === 'done' ? reason(c.mime) : '';
      const blocking = ready && !failed && c.status === 'done' && !!blockingReason(c.mime, caps, codeExec);
      return text ? [{ key: c.key, name: c.name, text, failed, blocking }] : [];
    }),
  );
  // The fix for blocking office files, offered once (on the first such note):
  // the same for every file, as the reason depends only on model and setting.
  const firstBlocking = $derived(notes.find((n) => n.blocking)?.key);
  const needsCode = $derived(!!firstBlocking && notes.some((n) => n.blocking && n.text === NEEDS_CODE));
  /** First model that can take office files (code execution with a container), when the user may switch. */
  const officeModel = $derived.by(() => {
    if (!firstBlocking || needsCode || !mode.canChooseModel) return null;
    for (const p of models.providers) {
      const m = p.models.find((m) => m.caps?.code_execution && m.caps.attach?.container_files);
      if (m) return { provider: p.id, model: m.id, label: models.label(p.id, m.id) };
    }
    return null;
  });
  const CODE_WARNING = '켜면 모델이 필요할 때 자동으로 코드를 실행합니다. 대화 내용이 실행 환경에 들어갈 수 있습니다.';
  async function enableCode() {
    const v = chat.current;
    // Optimistic, reverted (with an error toast) when saving fails: confirm
    // only once it is saved and still on. The toast repeats the notice the
    // tools popover shows next to the switch.
    await chat.setSettings({ code_execution: true });
    if (chat.current === v && chat.settings.code_execution) ui.toast('코드 실행을 켰습니다. ' + CODE_WARNING.replace(/^켜면 /, ''));
  }
  function switchModel() {
    const m = officeModel; // derived: null once the model changed
    if (!m) return;
    void chat.setModel(m.provider, m.model);
    ui.announce(`모델을 ${m.label}(으)로 바꿨습니다`);
  }
  /** Touch: a 40px tall hit area around the small text buttons. */
  const action =
    'relative ml-1 inline font-medium text-primary hover:underline pointer-coarse:after:absolute pointer-coarse:after:-inset-x-1.5 pointer-coarse:after:-inset-y-3';
</script>

{#if !list.empty}
  <!-- Touch: one horizontally scrolling row, so many chips never push the
       textarea and the send button off the screen. -->
  <div
    class="flex flex-wrap gap-2 px-3 pt-3 pointer-coarse:snap-x pointer-coarse:scroll-px-3 pointer-coarse:flex-nowrap pointer-coarse:overflow-x-auto pointer-coarse:overscroll-x-contain pointer-coarse:pb-1"
    role="list"
    aria-label="첨부 파일"
    data-attachment-list
  >
    {#each list.chips as chip (chip.key)}
      <div role="listitem" class="shrink-0 snap-start">
        <AttachmentChip {chip} {list} warning={reason(chip.mime)} />
      </div>
    {/each}
  </div>
  {#if notes.length}
    <!-- Desktop shows only the blocking notes (the rest are in the chip's
         tooltip). Touch: bottom padding keeps the fix button's 40px hit
         area inside the scrolling list. -->
    <ul
      class="max-h-[min(4rem,12dvh)] space-y-0.5 overflow-y-auto overscroll-contain px-3.5 pt-1.5 text-[11px] leading-4 {firstBlocking ? 'pointer-coarse:pb-3' : 'can-hover:hidden'}"
      data-attachment-notes
    >
      {#each notes as n (n.key)}
        <li class="flex min-w-0 gap-1 {n.failed ? 'text-danger' : 'text-muted-foreground'} {n.blocking ? '' : 'can-hover:hidden'}" data-attachment-note={n.blocking ? 'blocking' : n.failed ? 'failed' : 'warning'}>
          <TriangleAlert class="mt-0.5 size-3 shrink-0 {n.failed ? '' : 'text-amber-600'}" aria-hidden="true" />
          <span class="min-w-0 break-words"
            ><span class="inline-block max-w-[50%] truncate align-bottom font-medium">{n.name}</span>: {n.text}{#if n.key === firstBlocking}{#if needsCode}<button
                  type="button"
                  class={action}
                  data-tooltip={CODE_WARNING}
                  data-attachment-fix="code-execution"
                  onclick={enableCode}>코드 실행 켜기</button
                >{:else if officeModel}<button
                  type="button"
                  class={action}
                  data-tooltip="{officeModel.label}(으)로 바꿉니다"
                  aria-label="{officeModel.label}(으)로 모델 바꾸기"
                  data-attachment-fix="model"
                  onclick={switchModel}>모델 바꾸기 ({officeModel.label})</button
                >{/if}{/if}</span
          >
        </li>
      {/each}
    </ul>
  {/if}
{/if}
