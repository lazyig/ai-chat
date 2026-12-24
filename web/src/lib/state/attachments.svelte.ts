// Attachments of an unsent message (the composer, or the editor of the last
// user message): validation against the server's limits, client-side image
// preprocessing, uploads with progress (at most 2 at once, like the
// server; 1 for guests, whose uploads share one server slot), retry, and
// persistence of finished uploads per draft.
import { ApiError, AuthError, attachmentURL, uploadAttachment } from '../api';
import { errText, uploadErrorText } from '../errors';
import { ACCEPTED_LABEL, audioDuration, MAX_AUDIO_SECONDS, isContainerOnly, isTextType, kindOf } from '../filetypes';
import { IMAGE_TYPES, resolveType } from '../filetypes';
import { prepareImage } from '../image';
import { mode } from '../mode.svelte';
import { load, remove, save } from '../storage';
import type { AttachmentMeta, ModelCaps } from '../types';
import { models } from './models.svelte';
import { ui } from './ui.svelte';

export type ChipStatus = 'preparing' | 'uploading' | 'done' | 'error' | 'expired';

export interface Chip {
  key: string;
  name: string;
  mime: string;
  size: number;
  status: ChipStatus;
  /** 0..1 while uploading. */
  progress: number;
  error?: string;
  /** The server's original text of a failed upload (tooltip), when it differs from `error`. */
  errorDetail?: string;
  /** false: sending the same bytes again cannot help (a permanent rejection). */
  retryable?: boolean;
  meta?: AttachmentMeta;
  /** blob: URL of a local image (revoked on removal). */
  preview?: string;
  /** The bytes to (re)upload; dropped once uploaded. */
  blob?: Blob;
}

const MAX_UPLOADS = 2;
/** Guests: the server takes one guest upload at a time (and answers 429 busy to a second). */
const MAX_GUEST_UPLOADS = 1;
let running = 0;
const waiting: (() => void)[] = [];

async function slot(): Promise<() => void> {
  const max = mode.guest ? MAX_GUEST_UPLOADS : MAX_UPLOADS;
  if (running >= max) await new Promise<void>((r) => waiting.push(r));
  running++;
  return () => {
    running--;
    waiting.shift()?.();
  };
}

/**
 * Waits before automatic retries of an upload the server refused as busy
 * (429 busy: its upload slots are taken, e.g. by another tab or guest);
 * after these, the chip offers 다시 시도.
 */
export const BUSY_RETRY_MS = [700, 1800];

const sleep = (ms: number, signal: AbortSignal) =>
  new Promise<void>((resolve) => {
    const t = setTimeout(resolve, ms);
    signal.addEventListener('abort', () => (clearTimeout(t), resolve()), { once: true });
  });

/** A 429 busy (not a rate limit or quota): the same upload may work a moment later. */
const isBusy = (e: unknown) => e instanceof ApiError && e.status === 429 && e.code === 'busy';

export const attachKey = (conversationId: string) => 'attach:' + (conversationId || 'home');
export const editAttachKey = (conversationId: string) => 'editattach:' + conversationId;

export const isImage = (mime: string) => IMAGE_TYPES.includes(mime);

/**
 * A generated file that can be attached ("첨부로 사용"): a raster image
 * with known dimensions (within the pixel limits) and within the image
 * upload limit — the server checks the same when binding.
 */
export function usableGenerated(m: AttachmentMeta): boolean {
  const max = models.limits?.image_max_bytes ?? 0;
  return isImage(m.mime_type) && !!m.width && !!m.height && (!max || m.size_bytes <= max);
}

/** The warning of an office file the turn cannot use ('' when it can; docs 14). */
export const NEEDS_CODE = '이 파일은 코드 실행을 켜야 사용할 수 있습니다';

/** The warning of an office file on a model without a code execution container. */
export const NO_CONTAINER = '이 모델에서는 오피스 파일을 사용할 수 없습니다';

/**
 * Why an office/data file cannot be used with this model and the code
 * execution setting ('' when it can): it goes only into the code execution
 * container. Such a file blocks sending (the server refuses the turn).
 */
export function blockingReason(mime: string, caps: ModelCaps | null, codeExecution: boolean): string {
  if (!isContainerOnly(mime)) return '';
  if (!caps?.attach?.container_files || !caps.code_execution) return NO_CONTAINER;
  return codeExecution ? '' : NEEDS_CODE;
}

/** Names of the chips that block sending (blockingReason), for the send-time check. */
export function blockedFiles(chips: { name: string; mime: string }[], caps: ModelCaps | null, codeExecution: boolean): string[] {
  return chips.filter((c) => blockingReason(c.mime, caps, codeExecution)).map((c) => c.name);
}

/**
 * Why these chips cannot be sent ('' when they can), naming them: e.g.
 * "a.xlsx: 코드 실행을 켜야 보낼 수 있습니다" or "a.xlsx 외 1개: 이 모델에서는
 * 오피스 파일을 사용할 수 없습니다". Every blocked file has the same reason
 * (it depends only on the model and the setting).
 */
export function blockText(chips: { name: string; mime: string }[], caps: ModelCaps | null, codeExecution: boolean): string {
  const blocked = chips.filter((c) => blockingReason(c.mime, caps, codeExecution));
  if (!blocked.length) return '';
  const who = blocked.length > 1 ? `${blocked[0].name} 외 ${blocked.length - 1}개` : blocked[0].name;
  const why = blockingReason(blocked[0].mime, caps, codeExecution) === NEEDS_CODE ? '코드 실행을 켜야 보낼 수 있습니다' : NO_CONTAINER;
  return `${who}: ${why}`;
}

/**
 * One line naming the chips with a warning ("name: reason; …", '' when
 * none), announced to screen readers when it changes (e.g. after turning
 * code execution off).
 */
export function warningSummary(chips: { name: string; mime: string }[], caps: ModelCaps | null, codeExecution: boolean): string {
  return chips
    .map((c) => {
      const w = unsupportedReason(c.mime, caps, codeExecution);
      return w ? `${c.name}: ${w}` : '';
    })
    .filter(Boolean)
    .join('; ');
}

/** Why the model cannot take this type ('' when it can). */
export function unsupportedReason(mime: string, caps: ModelCaps | null, codeExecution = false): string {
  if (!caps) return '이 모델은 첨부를 지원하지 않습니다';
  if (isContainerOnly(mime)) return blockingReason(mime, caps, codeExecution);
  if (isTextType(mime)) return caps.attach?.text === false ? '이 모델은 텍스트 파일을 지원하지 않습니다' : '';
  if (mime === 'application/pdf') return caps.pdf ? '' : '이 모델은 PDF를 지원하지 않습니다';
  if (kindOf(mime) === 'audio') return caps.audio ? '' : '이 모델은 오디오를 지원하지 않습니다';
  if (kindOf(mime) === 'video') return caps.video ? '' : '이 모델은 동영상을 지원하지 않습니다';
  if (mime === 'image/gif') return caps.gif ? '' : '이 모델은 GIF를 지원하지 않습니다';
  return caps.images ? '' : '이 모델은 이미지를 지원하지 않습니다';
}

const fmtMB = (n: number) => (n / (1 << 20)).toFixed(n >= 10 << 20 ? 0 : 1) + 'MB';

function metaChip(m: AttachmentMeta): Chip {
  return { key: m.id, name: m.filename, mime: m.mime_type, size: m.size_bytes, status: 'done', progress: 1, meta: m };
}

let seq = 0;

export class AttachmentList {
  chips = $state<Chip[]>([]);
  #key: string | null;
  #aborts = new Map<string, AbortController>();

  /** `key`: localStorage key for finished uploads (null: not persisted). */
  constructor(key: string | null, private conversationId: () => string = () => '') {
    this.#key = key;
    if (key) {
      try {
        const metas = JSON.parse(load(key) || '[]') as AttachmentMeta[];
        if (Array.isArray(metas)) this.chips = metas.filter((m) => m && typeof m.id === 'string').map(metaChip);
      } catch {
        /* ignore */
      }
    }
  }

  /** Moves persistence to another key (a draft became a conversation). */
  rekey(key: string | null) {
    if (this.#key) remove(this.#key);
    this.#key = key;
    this.#persist();
  }

  get empty(): boolean {
    return this.chips.length === 0;
  }

  /** Every chip finished uploading (nothing pending, failed or expired). */
  get ready(): boolean {
    return this.chips.every((c) => c.status === 'done');
  }

  get busy(): boolean {
    return this.chips.some((c) => c.status === 'preparing' || c.status === 'uploading');
  }

  /**
   * Why sending is blocked by an office file this model and code execution
   * setting cannot use ('' when nothing blocks; blockText). Reactive.
   */
  blocked(caps: ModelCaps | null, codeExecution: boolean): string {
    return blockText(this.chips, caps, codeExecution);
  }

  get metas(): AttachmentMeta[] {
    return this.chips.filter((c) => c.status === 'done' && c.meta).map((c) => c.meta!);
  }

  /** Thumbnail URL of a chip (local blob, else the stored file). */
  thumb(c: Chip): string {
    if (!isImage(c.mime)) return '';
    return c.preview ?? (c.meta ? attachmentURL(c.meta.id) : '');
  }

  #persist() {
    if (!this.#key) return;
    const metas = this.metas;
    if (metas.length) save(this.#key, JSON.stringify(metas));
    else remove(this.#key);
  }

  #update(key: string, patch: Partial<Chip>) {
    const c = this.chips.find((x) => x.key === key);
    if (c) Object.assign(c, patch);
  }

  /** Replaces the list with stored attachments (editor of an existing message). */
  setFrom(metas: AttachmentMeta[] | undefined) {
    this.clear();
    this.chips = (metas ?? []).map(metaChip);
    this.#persist();
  }

  /**
   * Adds an attachment that is already stored and bound to this
   * conversation (a generated image: "첨부로 사용"); false if it cannot be
   * added (limits, already there).
   */
  addExisting(m: AttachmentMeta): boolean {
    const limits = models.limits;
    if (!limits?.attachments || !usableGenerated(m) || this.chips.length >= limits.max_per_message || this.chips.some((c) => c.key === m.id)) return false;
    this.chips.push(metaChip(m));
    this.#persist();
    return true;
  }

  /** Validates, preprocesses and uploads files. */
  add(files: Iterable<File>) {
    const limits = models.limits;
    if (!limits?.attachments) {
      ui.showError('이 서버에서는 첨부를 사용할 수 없습니다');
      return;
    }
    const batch: [string, File][] = [];
    for (const f of files) {
      if (this.chips.length >= limits.max_per_message) {
        ui.showError(`첨부는 메시지당 최대 ${limits.max_per_message}개입니다`);
        break;
      }
      const key = 'local-' + ++seq;
      this.chips.push({ key, name: f.name || 'file', mime: '', size: f.size, status: 'preparing', progress: 0 });
      batch.push([key, f]);
    }
    void this.#prepareBatch(batch);
  }

  /**
   * Prepares a batch concurrently, then checks the per-message total with
   * the prepared sizes (a 40 MiB photo may become 1 MiB) and uploads.
   */
  async #prepareBatch(batch: [string, File | Promise<File>][]) {
    const ready = await Promise.all(
      batch.map(async ([key, f]) => {
        try {
          return (await this.#prepare(key, await f)) ? key : null;
        } catch (e) {
          this.#update(key, { status: 'error', error: errText(e) });
          return null;
        }
      }),
    );
    for (const key of ready) if (key) this.#startUpload(key);
  }

  /**
   * Attaches a file stored on the server again (continuing in a new chat):
   * an attachment bound to one conversation cannot be bound to another, so
   * the client downloads it and uploads it as a new attachment. Chosen as
   * the simplest approach (no server-side copy endpoint); files are small
   * (images are already scaled to 2000px).
   */
  addStored(metas: AttachmentMeta[]) {
    const limits = models.limits;
    if (!limits?.attachments || !metas.length) return;
    const batch: [string, Promise<File>][] = [];
    for (const m of metas.slice(0, Math.max(0, limits.max_per_message - this.chips.length))) {
      const key = 'local-' + ++seq;
      this.chips.push({ key, name: m.filename, mime: m.mime_type, size: m.size_bytes, status: 'preparing', progress: 0 });
      batch.push([
        key,
        (async () => {
          const res = await fetch(attachmentURL(m.id, true), { cache: 'no-store', redirect: 'manual' });
          if (!res.ok) throw new Error(res.status === 410 ? '파일을 찾을 수 없음' : `내려받기 실패 (${res.status})`);
          return new File([await res.blob()], m.filename, { type: m.mime_type });
        })(),
      ]);
    }
    void this.#prepareBatch(batch);
  }

  /**
   * Resolves the type, checks per-file limits and preprocesses images.
   * Returns false when the chip was dropped or failed for good.
   */
  async #prepare(key: string, f: File): Promise<boolean> {
    const limits = models.limits!;
    const type = await resolveType(f);
    if (!this.chips.some((c) => c.key === key)) return false; // removed meanwhile
    if (f.size === 0) {
      // The server refuses it anyway (empty_file); say so before uploading.
      this.#drop(key);
      ui.showError(`빈 파일은 첨부할 수 없습니다: ${f.name || '파일'}`);
      return false;
    }
    if (!type || (limits.mime_types?.length && !limits.mime_types.includes(type))) {
      this.#drop(key);
      ui.showError(`지원하지 않는 형식입니다: ${f.name || f.type || '파일'} (${ACCEPTED_LABEL}만 가능)`);
      return false;
    }
    const kindMax = isTextType(type) ? limits.text_max_bytes : isContainerOnly(type) ? limits.file_max_bytes : 0;
    if (kindMax && f.size > kindMax) {
      this.#drop(key);
      ui.showError(`${isTextType(type) ? '텍스트·코드 파일' : '오피스 파일'}은 ${fmtMB(kindMax)}까지 첨부할 수 있습니다: ${f.name}`);
      return false;
    }
    if (type === 'application/pdf' && f.size > limits.pdf_max_bytes) {
      this.#drop(key);
      ui.showError(`PDF는 ${fmtMB(limits.pdf_max_bytes)}까지 첨부할 수 있습니다: ${f.name}`);
      return false;
    }
    const kind = kindOf(type);
    const mediaMax = kind === 'audio' ? limits.audio_max_bytes : kind === 'video' ? limits.video_max_bytes : 0;
    if (mediaMax && f.size > mediaMax) {
      this.#drop(key);
      ui.showError(`${kind === 'audio' ? '오디오는' : '동영상은'} ${fmtMB(mediaMax)}까지 첨부할 수 있습니다: ${f.name}`);
      return false;
    }
    if (kind === 'audio') {
      const duration = await audioDuration(f, type);
      if (!this.chips.some((c) => c.key === key)) return false;
      if (duration !== null && duration > MAX_AUDIO_SECONDS) {
        this.#drop(key);
        ui.showError(`오디오는 최대 20분까지 첨부할 수 있습니다: ${f.name}`);
        return false;
      }
    }
    const preview = isImage(type) && typeof URL.createObjectURL === 'function' ? URL.createObjectURL(f) : undefined;
    this.#update(key, { mime: type, preview });
    let blob: Blob = f;
    let name = f.name || 'file';
    let mime = type;
    if (isImage(type)) {
      const p = await prepareImage(f, type);
      ({ blob, name, type: mime } = p);
      if (!this.chips.some((c) => c.key === key)) return false;
      if (blob.size > limits.image_max_bytes) {
        this.#update(key, { status: 'error', error: `이미지는 ${fmtMB(limits.image_max_bytes)}까지 첨부할 수 있습니다`, size: blob.size });
        return false;
      }
    }
    this.#update(key, { name, mime, size: blob.size, blob });
    return true;
  }

  /**
   * Checks the per-message total (the admitted chips, with their prepared
   * sizes), then uploads. Over the limit
   * the chip keeps its prepared bytes, so it can be retried after removing
   * another one.
   */
  #startUpload(key: string) {
    const limits = models.limits!;
    const c = this.chips.find((x) => x.key === key);
    if (!c?.blob) return;
    // Admitted chips only: uploading or uploaded. Chips still preparing are
    // checked when their turn comes; failed ones are re-checked on retry.
    const counts = (x: Chip) => x.key !== key && (x.status === 'uploading' || x.status === 'done');
    const others = this.chips.filter(counts).reduce((n, x) => n + x.size, 0);
    if (others + c.size > limits.message_max_bytes) {
      this.#update(key, { status: 'error', error: `메시지당 첨부 합계는 ${fmtMB(limits.message_max_bytes)}까지입니다`, errorDetail: undefined, retryable: true });
      return;
    }
    // #upload marks the chip uploading synchronously, so the next chip of
    // the batch counts it.
    void this.#upload(key);
  }

  /** Removes a chip that never became an attachment (rejected type/size). */
  #drop(key: string) {
    const c = this.chips.find((x) => x.key === key);
    if (c?.preview) URL.revokeObjectURL(c.preview);
    this.chips = this.chips.filter((x) => x.key !== key);
  }

  async #upload(key: string) {
    const c = this.chips.find((x) => x.key === key);
    if (!c?.blob) return;
    const { blob, name, mime } = c;
    this.#update(key, { status: 'uploading', progress: 0, error: undefined, errorDetail: undefined, retryable: undefined });
    const ac = new AbortController();
    this.#aborts.set(key, ac);
    const release = await slot();
    try {
      if (ac.signal.aborted) return;
      const send = () =>
        uploadAttachment(blob, name, {
          mime,
          conversationId: this.conversationId() || undefined,
          signal: ac.signal,
          onProgress: (loaded, total) => {
            if (!ac.signal.aborted) this.#update(key, { progress: total ? loaded / total : 0 });
          },
        });
      let meta: AttachmentMeta | undefined;
      for (let attempt = 0; !meta; attempt++) {
        try {
          meta = await send();
        } catch (e) {
          // Busy: wait (Retry-After when given, plus jitter) and send again;
          // a long wait is left to the user (the chip's 다시 시도).
          const after = isBusy(e) ? (e as ApiError).retryAfter * 1000 : 0;
          if (ac.signal.aborted || !isBusy(e) || attempt >= BUSY_RETRY_MS.length || after > 5000) throw e;
          await sleep(Math.max(after, BUSY_RETRY_MS[attempt]) + Math.random() * BUSY_RETRY_MS[attempt] * 0.4, ac.signal);
          if (ac.signal.aborted) return;
          this.#update(key, { progress: 0 });
        }
      }
      if (ac.signal.aborted) return;
      this.#update(key, { status: 'done', progress: 1, meta, blob: undefined, name: meta.filename, size: meta.size_bytes });
      this.#persist();
    } catch (e) {
      if (ac.signal.aborted) return;
      if (e instanceof AuthError) {
        // Retrying after signing in again works.
        this.#update(key, { status: 'error', error: '세션이 만료되었습니다' });
        return;
      }
      const { text, retry } = uploadErrorText(e);
      const raw = e instanceof ApiError ? e.raw : '';
      this.#update(key, { status: 'error', error: text, errorDetail: raw && raw !== text ? raw : undefined, retryable: retry });
    } finally {
      release();
      if (this.#aborts.get(key) === ac) this.#aborts.delete(key);
    }
  }

  /** Uploads a failed chip again (expired ones must be attached again). */
  retry(key: string) {
    const c = this.chips.find((x) => x.key === key);
    if (c && this.canRetry(c)) this.#startUpload(key);
  }

  /**
   * A failed chip that may upload on another try: network errors, busy or
   * server errors, and the per-message total (after removing another
   * chip); not a permanent rejection of the file.
   */
  canRetry(c: Chip): boolean {
    return c.status === 'error' && !!c.blob && c.retryable !== false;
  }

  remove(key: string) {
    const c = this.chips.find((x) => x.key === key);
    if (!c) return;
    this.#aborts.get(key)?.abort();
    if (c.preview) URL.revokeObjectURL(c.preview);
    this.chips = this.chips.filter((x) => x.key !== key);
    this.#persist();
  }

  /**
   * The server no longer knows these uploads (409 attachment_expired): ask
   * to attach them again. `ids` = the ones the server reported; empty or
   * absent marks every finished chip.
   */
  markExpired(ids?: string[]) {
    const only = ids?.length ? new Set(ids) : null;
    for (const c of this.chips) {
      if (c.status === 'done' && (!only || (c.meta && only.has(c.meta.id)))) Object.assign(c, { status: 'expired', error: '만료됨 — 다시 첨부' });
    }
    this.#persist();
  }

  /** Takes the finished chips out for sending (restore() puts them back on failure). */
  take(): Chip[] {
    const taken = this.chips;
    this.chips = [];
    if (this.#key) remove(this.#key);
    return taken;
  }

  restore(chips: Chip[]) {
    if (!chips.length) return;
    const known = new Set(this.chips.map((c) => c.key));
    this.chips = [...chips.filter((c) => !known.has(c.key)), ...this.chips];
    this.#persist();
  }

  /** Releases everything (sent, or the editor closed). */
  clear() {
    for (const c of this.chips) {
      this.#aborts.get(c.key)?.abort();
      if (c.preview) URL.revokeObjectURL(c.preview);
    }
    this.chips = [];
    if (this.#key) remove(this.#key);
  }

  /** Releases blob previews of chips that were sent (their stored file is shown now). */
  static dispose(chips: Chip[]) {
    for (const c of chips) if (c.preview) URL.revokeObjectURL(c.preview);
  }
}

/** Files from a drop or paste (DataTransfer), images and PDFs alike. */
export function filesOf(dt: DataTransfer | null): File[] {
  if (!dt) return [];
  if (dt.files?.length) return Array.from(dt.files);
  const out: File[] = [];
  for (const item of Array.from(dt.items ?? [])) {
    if (item.kind === 'file') {
      const f = item.getAsFile();
      if (f) out.push(f);
    }
  }
  return out;
}

/**
 * Files to take from a paste: none when the clipboard also has plain text
 * (the text pastes normally; e.g. copying cells from an office app offers
 * text, HTML and an image), otherwise its files. HTML alone does not count:
 * "copy image" in a browser offers an <img> tag and the image file.
 */
export function pasteFiles(dt: DataTransfer | null): File[] {
  if (!dt) return [];
  const types = Array.from(dt.types ?? []);
  if (types.includes('text/plain') && (typeof dt.getData !== 'function' || dt.getData('text/plain').trim() !== '')) return [];
  return filesOf(dt);
}

/** A drag carries files (not text or a link). */
export function dragHasFiles(e: DragEvent): boolean {
  return !!e.dataTransfer && Array.from(e.dataTransfer.types ?? []).includes('Files');
}
