// AttachmentList: uploads (progress, failure/retry, removal, concurrency),
// persistence and expiry, with the upload and image steps mocked.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { AttachmentMeta } from '../types';

type Call = {
  blob: Blob;
  name: string;
  opts: { mime?: string; signal?: AbortSignal; onProgress?: (l: number, t: number) => void };
  resolve: (m: AttachmentMeta) => void;
  reject: (e: unknown) => void;
};
const calls: Call[] = [];

vi.mock('../api', async (orig) => {
  const real = await orig<typeof import('../api')>();
  return {
    ...real,
    uploadAttachment: (blob: Blob, name: string, opts: Call['opts'] = {}) =>
      new Promise<AttachmentMeta>((resolve, reject) => {
        calls.push({ blob, name, opts, resolve, reject });
        opts.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')));
      }),
  };
});
/** Size the mocked image preprocessing produces (null: the original file). */
let preparedSize: number | null = null;
vi.mock('../image', async (orig) => {
  const real = await orig<typeof import('../image')>();
  return {
    ...real,
    prepareImage: async (f: File, type: string) => {
      await new Promise((r) => setTimeout(r, 1)); // runs concurrently, like a real decode
      return preparedSize === null ? { blob: f, name: f.name, type } : { blob: new Blob([new Uint8Array(preparedSize)], { type: 'image/jpeg' }), name: f.name, type: 'image/jpeg' };
    },
  };
});

const { AttachmentList, BUSY_RETRY_MS, pasteFiles, blockingReason, blockedFiles, blockText, unsupportedReason, warningSummary, NEEDS_CODE, NO_CONTAINER } = await import('./attachments.svelte');
const { ConnectionError } = await import('../errors');
const { models } = await import('./models.svelte');
const { ApiError } = await import('../api');
const { sniffType, resolveType } = await import('../filetypes');

const PNG = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0]);
const PDF = new TextEncoder().encode('%PDF-1.7\n');
const file = (name: string, bytes: Uint8Array, type = '') => new File([bytes as BlobPart], name, { type });
const meta = (id: string, mime = 'image/png'): AttachmentMeta => ({ id, filename: id, mime_type: mime, size_bytes: 12, width: 1, height: 1 });
const flush = async (n = 5) => {
  for (let k = 0; k < n; k++) await new Promise((r) => setTimeout(r, 0));
};
const until = async (cond: () => boolean) => {
  for (let k = 0; k < 200 && !cond(); k++) await new Promise((r) => setTimeout(r, 2));
  if (!cond()) throw new Error('timeout');
};

let revoked: string[] = [];
beforeEach(() => {
  calls.length = 0;
  revoked = [];
  preparedSize = null;
  localStorage.clear();
  models.limits = {
    attachments: true, image_max_bytes: 10 << 20, pdf_max_bytes: 32 << 20, max_per_message: 10, message_max_bytes: 64 << 20,
    mime_types: ['image/png', 'image/jpeg', 'image/webp', 'image/gif', 'application/pdf'],
  };
  let n = 0;
  URL.createObjectURL = () => 'blob:' + ++n;
  URL.revokeObjectURL = (u: string) => void revoked.push(u);
});
afterEach(async () => {
  // Settle what a test left running (frees the shared upload slots).
  for (const c of calls) c.reject(new Error('cleanup'));
  await flush();
});

describe('AttachmentList', () => {
  it('uploads with progress and the resolved mime; persists done chips', async () => {
    const list = new AttachmentList('attach:t1');
    list.add([file('a.png', PNG, 'application/octet-stream')]);
    await until(() => calls.length === 1);
    expect(calls[0].opts.mime).toBe('image/png');
    expect(list.chips[0].status).toBe('uploading');
    calls[0].opts.onProgress?.(5, 10);
    expect(list.chips[0].progress).toBe(0.5);
    expect(list.ready).toBe(false);
    calls[0].resolve(meta('m1'));
    await until(() => list.chips[0].status === 'done');
    expect(list.metas.map((m) => m.id)).toEqual(['m1']);
    expect(JSON.parse(localStorage.getItem('attach:t1')!)[0].id).toBe('m1');
    // A new list on the same key (reload) shows it again.
    expect(new AttachmentList('attach:t1').metas.map((m) => m.id)).toEqual(['m1']);
  });

  it('uploads native recordings without image processing, under the media limit', async () => {
    models.limits = { ...models.limits!, audio_max_bytes: 12, video_max_bytes: 16, mime_types: ['audio/mpeg', 'video/mp4'] };
    const list = new AttachmentList('attach:media');
    list.add([file('voice.mp3', new Uint8Array(12), 'audio/mpeg'),
      file('clip.mp4', new Uint8Array(8), 'video/mp4'),
      file('too-large.mp4', new Uint8Array(17), 'video/mp4'),
      file('too-large.mp3', new Uint8Array(13), 'audio/mpeg')]);
    await until(() => calls.length === 2);
    expect(calls.map((c) => c.opts.mime).sort()).toEqual(['audio/mpeg', 'video/mp4']);
    expect(list.chips.map((c) => c.name)).toEqual(['voice.mp3', 'clip.mp4']);
    expect(list.chips.every((c) => !c.preview)).toBe(true);
    calls[0].resolve(meta('audio', 'audio/mpeg'));
    calls[1].resolve(meta('video', 'video/mp4'));
    await until(() => list.chips.every((c) => c.status === 'done'));
    expect(new AttachmentList('attach:media').metas.map((m) => m.mime_type)).toEqual(['audio/mpeg', 'video/mp4']);
  });

  it('rejects audio over 20 minutes when local metadata is readable', async () => {
    models.limits = { ...models.limits!, audio_max_bytes: 32 << 20, mime_types: ['audio/mpeg'] };
    const canPlay = vi.spyOn(HTMLMediaElement.prototype, 'canPlayType').mockReturnValue('probably');
    const duration = vi.spyOn(HTMLMediaElement.prototype, 'duration', 'get').mockReturnValue(1201);
    const src = vi.spyOn(HTMLMediaElement.prototype, 'src', 'set').mockImplementation(function(this: HTMLMediaElement) {
      queueMicrotask(() => this.dispatchEvent(new Event('loadedmetadata')));
    });
    try {
      const list = new AttachmentList(null);
      list.add([file('long.mp3', new Uint8Array(12), 'audio/mpeg')]);
      await until(() => list.chips.length === 0);
      expect(src).toHaveBeenCalled();
      expect(calls).toHaveLength(0);
      expect(revoked).toEqual(['blob:1']);
    } finally {
      canPlay.mockRestore();
      duration.mockRestore();
      src.mockRestore();
    }
  });

  it('failure then retry', async () => {
    const list = new AttachmentList(null);
    list.add([file('d.pdf', PDF, 'application/pdf')]);
    await until(() => calls.length === 1);
    calls[0].reject(new ApiError(503, 'unavailable'));
    await until(() => list.chips[0].status === 'error');
    expect(list.canRetry(list.chips[0])).toBe(true);
    list.retry(list.chips[0].key);
    await until(() => calls.length === 2);
    expect(calls[1].opts.mime).toBe('application/pdf');
    calls[1].resolve(meta('p1', 'application/pdf'));
    await until(() => list.chips[0].status === 'done');
  });

  it('a permanent rejection gets Korean text, keeps the server text and offers no retry', async () => {
    const list = new AttachmentList(null);
    list.add([file('d.pdf', PDF, 'application/pdf')]);
    await until(() => calls.length === 1);
    calls[0].reject(new ApiError(415, 'the file content does not match its type application/pdf', 'unsupported_media_type', '', { detail: { reason: 'type_mismatch' } }));
    await until(() => list.chips[0].status === 'error');
    const c = list.chips[0];
    expect(c.error).toBe('파일 내용이 형식과 맞지 않습니다');
    expect(c.errorDetail).toBe('the file content does not match its type application/pdf');
    expect(list.canRetry(c)).toBe(false);
    list.retry(c.key);
    await flush();
    expect(calls.length).toBe(1);
  });

  it('a busy server (429 busy) is retried automatically, then offers 다시 시도', async () => {
    const saved = [...BUSY_RETRY_MS];
    BUSY_RETRY_MS.splice(0, saved.length, 5, 5);
    try {
      const list = new AttachmentList(null);
      list.add([file('d.pdf', PDF, 'application/pdf')]);
      await until(() => calls.length === 1);
      calls[0].reject(new ApiError(429, 'too many uploads at once; try again shortly', 'busy'));
      await until(() => calls.length === 2);
      expect(list.chips[0].status).toBe('uploading');
      calls[1].resolve(meta('p1', 'application/pdf'));
      await until(() => list.chips[0].status === 'done');

      // Busy on every try: an error chip that can be retried by hand.
      list.add([file('e.pdf', PDF, 'application/pdf')]);
      await until(() => calls.length === 3);
      calls[2].reject(new ApiError(429, 'busy', 'busy'));
      await until(() => calls.length === 4);
      calls[3].reject(new ApiError(429, 'busy', 'busy'));
      await until(() => calls.length === 5);
      calls[4].reject(new ApiError(429, 'busy', 'busy'));
      await until(() => list.chips[1].status === 'error');
      expect(calls.length).toBe(5);
      expect(list.chips[1].error).toBe('업로드가 몰려 있습니다. 잠시 후 다시 시도하세요');
      expect(list.canRetry(list.chips[1])).toBe(true);

      // A rate limit (429 rate_limited) is not retried automatically.
      list.add([file('f.pdf', PDF, 'application/pdf')]);
      await until(() => calls.length === 6);
      calls[5].reject(new ApiError(429, 'slow down', 'rate_limited'));
      await until(() => list.chips[2].status === 'error');
      await flush();
      expect(calls.length).toBe(6);
    } finally {
      BUSY_RETRY_MS.splice(0, BUSY_RETRY_MS.length, ...saved);
    }
  });

  it('guests upload one file at a time (the server has one guest slot)', async () => {
    const { mode } = await import('../mode.svelte');
    mode.guest = true;
    try {
      const list = new AttachmentList(null);
      list.add([file('a.pdf', PDF, 'application/pdf'), file('b.pdf', PDF, 'application/pdf')]);
      await until(() => calls.length === 1);
      await flush(10);
      expect(calls.length).toBe(1);
      calls[0].resolve(meta('a', 'application/pdf'));
      await until(() => calls.length === 2);
      calls[1].resolve(meta('b', 'application/pdf'));
      await until(() => list.chips.every((c) => c.status === 'done'));
    } finally {
      mode.guest = false;
    }
  });

  it('network failures and server errors can be retried', async () => {
    const list = new AttachmentList(null);
    list.add([file('a.pdf', PDF, 'application/pdf'), file('b.pdf', PDF, 'application/pdf')]);
    await until(() => calls.length === 2);
    calls[0].reject(new ConnectionError('upload failed'));
    calls[1].reject(new ApiError(502, 'bad gateway'));
    await until(() => list.chips.every((c) => c.status === 'error'));
    expect(list.chips.map((c) => list.canRetry(c))).toEqual([true, true]);
    list.retry(list.chips[0].key);
    await until(() => calls.length === 3);
    expect(list.chips[0].status).toBe('uploading');
    expect(list.chips[0].retryable).toBeUndefined();
  });

  it('drops empty files before uploading', async () => {
    const list = new AttachmentList(null);
    list.add([file('empty.pdf', new Uint8Array(0), 'application/pdf')]);
    await flush(10);
    expect(list.chips).toEqual([]);
    expect(calls.length).toBe(0);
  });

  it('removing during upload aborts it, revokes the preview and ignores late results', async () => {
    const list = new AttachmentList(null);
    list.add([file('a.png', PNG, 'image/png')]);
    await until(() => calls.length === 1);
    const preview = list.chips[0].preview!;
    const c = calls[0];
    list.remove(list.chips[0].key);
    expect(c.opts.signal?.aborted).toBe(true);
    expect(revoked).toContain(preview);
    c.opts.onProgress?.(1, 2);
    c.resolve(meta('late'));
    await flush();
    expect(list.chips).toEqual([]);
  });

  it('uploads at most two files at once', async () => {
    const list = new AttachmentList(null);
    list.add([file('1.png', PNG, 'image/png'), file('2.png', PNG, 'image/png'), file('3.png', PNG, 'image/png')]);
    await until(() => calls.length === 2);
    await flush();
    expect(calls).toHaveLength(2);
    calls[0].resolve(meta('x1'));
    await until(() => calls.length === 3);
    calls[1].resolve(meta('x2'));
    calls[2].resolve(meta('x3'));
    await until(() => list.ready);
    expect(list.metas.map((m) => m.id)).toEqual(['x1', 'x2', 'x3']);
  });

  it('checks the per-message total with prepared sizes (large photos that shrink)', async () => {
    models.limits!.image_max_bytes = 10 << 20;
    models.limits!.message_max_bytes = 64 << 20;
    preparedSize = 1 << 20;
    // 40 MiB of zeros with a PNG signature; set() avoids a slow per-byte map.
    const big = () => {
      const b = new Uint8Array(40 << 20);
      b.set(PNG.subarray(0, 8));
      return file('big.png', b, 'image/png');
    };
    const list = new AttachmentList(null);
    list.add([big(), big(), big()]);
    await until(() => calls.length === 2);
    calls[0].resolve(meta('b1'));
    await until(() => calls.length === 3);
    calls[1].resolve(meta('b2'));
    calls[2].resolve(meta('b3'));
    await until(() => list.ready);
    expect(list.chips.every((c) => c.status === 'done')).toBe(true);
    expect(calls.every((c) => c.blob.size === 1 << 20)).toBe(true);
  });

  it('over the per-message total: the chip keeps its bytes and can be retried after removing another', async () => {
    models.limits!.message_max_bytes = (5 << 20) / 2; // 2.5 MiB
    preparedSize = 1 << 20;
    const list = new AttachmentList(null);
    list.add([file('1.png', PNG, 'image/png'), file('2.png', PNG, 'image/png'), file('3.png', PNG, 'image/png')]);
    await until(() => calls.length === 2);
    await until(() => list.chips[2].status === 'error');
    expect(list.chips[2].error).toContain('합계');
    expect(list.canRetry(list.chips[2])).toBe(true);
    calls[0].resolve({ ...meta('r1'), size_bytes: 1 << 20 });
    calls[1].resolve({ ...meta('r2'), size_bytes: 1 << 20 });
    await until(() => list.chips[1].status === 'done');
    // Still too much while both others stay.
    list.retry(list.chips[2].key);
    await flush();
    expect(calls).toHaveLength(2);
    expect(list.chips[2].status).toBe('error');
    list.remove(list.chips[0].key);
    list.retry(list.chips.at(-1)!.key);
    await until(() => calls.length === 3);
    expect(calls[2].blob.size).toBe(1 << 20);
    calls[2].resolve(meta('r3'));
    await until(() => list.ready);
    expect(list.metas.map((m) => m.id)).toEqual(['r2', 'r3']);
  });

  it('rejects unknown types without uploading', async () => {
    const list = new AttachmentList(null);
    list.add([file('a.heic', new Uint8Array([1, 2, 3]), 'image/heic')]);
    await flush();
    expect(list.chips).toEqual([]);
    expect(calls).toHaveLength(0);
  });

  it('markExpired marks only the reported ids (all when none given)', () => {
    const list = new AttachmentList(null);
    list.setFrom([meta('a'), meta('b')]);
    list.markExpired(['b']);
    expect(list.chips.map((c) => c.status)).toEqual(['done', 'expired']);
    list.markExpired([]);
    expect(list.chips.map((c) => c.status)).toEqual(['expired', 'expired']);
  });
});

describe('mime resolution', () => {
  it('sniffs magic bytes', () => {
    expect(sniffType(PNG)).toBe('image/png');
    expect(sniffType(new Uint8Array([0xff, 0xd8, 0xff, 0xe0]))).toBe('image/jpeg');
    expect(sniffType(new TextEncoder().encode('GIF89a'))).toBe('image/gif');
    expect(sniffType(new TextEncoder().encode('RIFF\0\0\0\0WEBPVP8 '))).toBe('image/webp');
    expect(sniffType(PDF)).toBe('application/pdf');
    expect(sniffType(new Uint8Array([1, 2, 3]))).toBe('');
  });

  it('maps image/jpg and sniffs empty/octet-stream types before the extension', async () => {
    expect(await resolveType(file('a.jpg', new Uint8Array([0xff, 0xd8, 0xff]), 'image/jpg'))).toBe('image/jpeg');
    expect(await resolveType(file('a.bin', PNG, 'application/octet-stream'))).toBe('image/png');
    expect(await resolveType(file('scan.pdf', new Uint8Array([0]), ''))).toBe('application/pdf');
    expect(await resolveType(file('x.png', PDF, ''))).toBe('application/pdf');
    expect(await resolveType(file('a.heic', PNG, 'image/heic'))).toBe('');
  });
});

describe('paste rule', () => {
  const dt = (types: string[], files: File[], data: Record<string, string> = {}) =>
    ({ types, files, items: [], getData: (t: string) => data[t] ?? '' }) as unknown as DataTransfer;
  it('takes files only when the clipboard has no plain text', () => {
    const f = file('a.png', PNG, 'image/png');
    expect(pasteFiles(dt(['Files'], [f]))).toEqual([f]);
    // An office copy: text, HTML and a picture of it; the text pastes.
    expect(pasteFiles(dt(['text/plain', 'text/html', 'Files'], [f], { 'text/plain': 'a\tb', 'text/html': '<table>' }))).toEqual([]);
    // "Copy image" in a browser: an <img> tag and the file.
    expect(pasteFiles(dt(['text/html', 'Files'], [f], { 'text/html': '<img src="x.png">' }))).toEqual([f]);
    // Blank plain text does not count either.
    expect(pasteFiles(dt(['text/plain', 'text/html', 'Files'], [f], { 'text/plain': ' \n', 'text/html': '<img>' }))).toEqual([f]);
    expect(pasteFiles(dt(['text/html'], [], { 'text/html': '<b>x</b>' }))).toEqual([]);
    expect(pasteFiles(null)).toEqual([]);
  });
});

describe('data and office files (docs 14)', () => {
  const caps = (code: boolean, container: boolean) => ({
    images: true, pdf: true, gif: false, thinking_display: false, efforts: [], web_search: false, web_fetch: false, code_execution: code,
    attach: { text: true, container_files: container },
  });
  const XLSX = 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet';

  it('office files need code execution on a model with a container; text files go everywhere', () => {
    expect(blockingReason(XLSX, caps(true, true), true)).toBe('');
    expect(blockingReason(XLSX, caps(true, true), false)).toBe(NEEDS_CODE);
    expect(blockingReason(XLSX, caps(true, false), true)).toBe(NO_CONTAINER);
    expect(blockingReason(XLSX, caps(false, false), true)).toBe(NO_CONTAINER);
    expect(blockingReason('text/csv', caps(false, false), false)).toBe('');
    expect(unsupportedReason('text/csv', caps(false, false))).toBe('');
    expect(unsupportedReason('audio/mpeg', caps(false, false))).toContain('오디오');
    expect(unsupportedReason('video/mp4', caps(false, false))).toContain('동영상');
    expect(unsupportedReason('audio/mpeg', { ...caps(false, false), audio: true })).toBe('');
    expect(unsupportedReason('video/mp4', { ...caps(false, false), video: true })).toBe('');
    expect(unsupportedReason(XLSX, caps(true, true))).toBe(NEEDS_CODE);
    expect(unsupportedReason(XLSX, caps(true, true), true)).toBe('');
    expect(blockedFiles([{ name: 'a.xlsx', mime: XLSX }, { name: 'b.csv', mime: 'text/csv' }], caps(true, true), false)).toEqual(['a.xlsx']);
    expect(warningSummary([{ name: 'a.xlsx', mime: XLSX }, { name: 'b.csv', mime: 'text/csv' }], caps(true, true), false)).toBe('a.xlsx: ' + NEEDS_CODE);
    expect(warningSummary([{ name: 'a.xlsx', mime: XLSX }], caps(true, true), true)).toBe('');
  });

  it('says up front why office files block sending', () => {
    const chips = [{ name: 'a.xlsx', mime: XLSX }, { name: 'b.csv', mime: 'text/csv' }, { name: 'c.docx', mime: 'application/vnd.openxmlformats-officedocument.wordprocessingml.document' }];
    expect(blockText(chips, caps(true, true), true)).toBe('');
    expect(blockText(chips.slice(0, 2), caps(true, true), false)).toBe('a.xlsx: 코드 실행을 켜야 보낼 수 있습니다');
    expect(blockText(chips, caps(true, true), false)).toBe('a.xlsx 외 1개: 코드 실행을 켜야 보낼 수 있습니다');
    expect(blockText(chips, caps(false, false), true)).toBe('a.xlsx 외 1개: ' + NO_CONTAINER);
    expect(blockText(chips.slice(1, 2), null, false)).toBe('');
    const list = new AttachmentList(null);
    list.setFrom([meta('a.xlsx', XLSX)]);
    expect(list.blocked(caps(true, true), false)).toBe('a.xlsx: 코드 실행을 켜야 보낼 수 있습니다');
    expect(list.blocked(caps(true, true), true)).toBe('');
  });

  it('uploads text and office files with their resolved types and kind limits', async () => {
    models.limits = { ...models.limits!, text_max_bytes: 8, file_max_bytes: 1 << 20, mime_types: [] };
    const list = new AttachmentList(null);
    list.add([file('s.csv', new TextEncoder().encode('a,b\n'), 'application/vnd.ms-excel'), file('w.xlsx', new Uint8Array([0x50, 0x4b, 3, 4]))]);
    await until(() => calls.length === 2);
    expect(calls.map((c) => c.opts.mime).sort()).toEqual([XLSX, 'text/csv']);
    expect(list.chips.every((c) => !c.preview)).toBe(true);
    // Over the text limit: dropped with an error.
    list.add([file('big.txt', new Uint8Array(9))]);
    await flush(10);
    expect(list.chips.map((c) => c.name)).toEqual(['s.csv', 'w.xlsx']);
  });
});
