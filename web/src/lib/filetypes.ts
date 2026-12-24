// Attachment types (docs/multimodal-design.md 14), mirroring the server's
// registry (internal/blob/types.go): images and PDFs as before; text files
// (data, markup, source code) go to every model as text documents; office
// files (xlsx, xls, docx, pptx) are usable only with code execution.
// Browsers report text/office types inconsistently (.csv as
// application/vnd.ms-excel on Windows, .py as '' or text/x-python), so the
// client resolves them by extension and declares the type; the server
// checks the content (UTF-8 text, ZIP/OOXML structure, CFB header).

import type { Limits, ModelCaps } from './types';

export type AttachKind = 'image' | 'pdf' | 'audio' | 'video' | 'text' | 'file';

export const MIME_XLSX = 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet';
export const MIME_DOCX = 'application/vnd.openxmlformats-officedocument.wordprocessingml.document';
export const MIME_PPTX = 'application/vnd.openxmlformats-officedocument.presentationml.presentation';
export const MIME_XLS = 'application/vnd.ms-excel';

/** [mime, kind, extensions (first canonical)] — keep in sync with the server. */
const TYPES: [string, AttachKind, string[]][] = [
  ['image/png', 'image', ['png']],
  ['image/jpeg', 'image', ['jpg', 'jpeg']],
  ['image/webp', 'image', ['webp']],
  ['image/gif', 'image', ['gif']],
  ['application/pdf', 'pdf', ['pdf']],
  ['audio/wav', 'audio', ['wav']],
  ['audio/mpeg', 'audio', ['mp3']],
  ['audio/mp4', 'audio', ['m4a']],
  ['audio/webm', 'audio', ['webm']],
  ['audio/ogg', 'audio', ['ogg']],
  ['video/mp4', 'video', ['mp4']],
  ['text/plain', 'text', ['txt', 'text', 'log', 'ini', 'cfg', 'conf', 'env', 'properties', 'gitignore', 'dockerfile', 'makefile']],
  ['text/csv', 'text', ['csv']],
  ['text/tab-separated-values', 'text', ['tsv', 'tab']],
  ['text/markdown', 'text', ['md', 'markdown', 'mdx']],
  ['application/json', 'text', ['json', 'ipynb', 'geojson']],
  ['application/x-ndjson', 'text', ['jsonl', 'ndjson']],
  ['application/xml', 'text', ['xml']],
  ['application/yaml', 'text', ['yaml', 'yml']],
  ['text/html', 'text', ['html', 'htm']],
  ['text/css', 'text', ['css', 'scss', 'sass', 'less']],
  ['text/javascript', 'text', ['js', 'mjs', 'cjs', 'jsx']],
  ['text/x-typescript', 'text', ['ts', 'tsx', 'mts', 'cts']],
  ['text/x-python', 'text', ['py', 'pyi']],
  ['text/x-go', 'text', ['go', 'mod']],
  ['text/x-java', 'text', ['java']],
  ['text/x-kotlin', 'text', ['kt', 'kts']],
  ['text/x-c', 'text', ['c', 'h']],
  ['text/x-c++', 'text', ['cpp', 'cc', 'cxx', 'hpp', 'hh', 'hxx']],
  ['text/x-csharp', 'text', ['cs']],
  ['text/x-rust', 'text', ['rs']],
  ['text/x-ruby', 'text', ['rb']],
  ['text/x-php', 'text', ['php']],
  ['text/x-swift', 'text', ['swift']],
  ['text/x-shellscript', 'text', ['sh', 'bash', 'zsh']],
  ['text/x-sql', 'text', ['sql']],
  ['text/x-r', 'text', ['r']],
  ['text/x-lua', 'text', ['lua']],
  ['text/x-scala', 'text', ['scala']],
  ['text/x-vue', 'text', ['vue', 'svelte']],
  ['application/toml', 'text', ['toml']],
  [MIME_XLSX, 'file', ['xlsx']],
  [MIME_XLS, 'file', ['xls']],
  [MIME_DOCX, 'file', ['docx']],
  [MIME_PPTX, 'file', ['pptx']],
];

const BY_MIME = new Map(TYPES.map(([m, k, e]) => [m, { kind: k, exts: e }]));
const BY_EXT = new Map(TYPES.flatMap(([m, , e]) => e.map((x) => [x, m] as const)));

/** The kind of an accepted type, or '' (unknown types). */
export function kindOf(mime: string): AttachKind | '' {
  return BY_MIME.get(mime)?.kind ?? '';
}

export const isTextType = (mime: string) => kindOf(mime) === 'text';
/** Office/data files: usable only with code execution. */
export const isContainerOnly = (mime: string) => kindOf(mime) === 'file';

/** The lower-case extension of a file name (".env" → "env"; "Dockerfile" counts by its whole name). */
export function extOf(name: string): string {
  const base = (name.split(/[\\/]/).pop() ?? '').toLowerCase();
  const dot = base.lastIndexOf('.');
  if (dot >= 0) return base.slice(dot + 1); // ".env" → "env", like the server (path.Ext)
  return base;
}

/** The text/office type a file name's extension stands for ('' if none). */
export function typeByExtension(name: string): string {
  const m = BY_EXT.get(extOf(name)) ?? '';
  const k = kindOf(m);
  return k === 'text' || k === 'file' ? m : '';
}

export const IMAGE_TYPES = ['image/png', 'image/jpeg', 'image/webp', 'image/gif'];
/** Media recognized by MIME type (images and PDF also by magic bytes). */
export const MEDIA_TYPES = [...IMAGE_TYPES, 'application/pdf', 'audio/wav', 'audio/mpeg', 'audio/mp4', 'audio/webm', 'audio/ogg', 'video/mp4'];

const EXT_TYPES: Record<string, string> = {
  png: 'image/png',
  jpg: 'image/jpeg',
  jpeg: 'image/jpeg',
  webp: 'image/webp',
  gif: 'image/gif',
  pdf: 'application/pdf',
  wav: 'audio/wav',
  mp3: 'audio/mpeg',
  m4a: 'audio/mp4',
  ogg: 'audio/ogg',
  // WebM can contain video; accept it only with the explicit audio MIME.
  mp4: 'video/mp4',
};

/**
 * The upload MIME type of a file, or '' if not accepted (HEIC, …): text and
 * office files by their extension (browsers disagree on their types; the
 * server checks the content), images and PDFs by their type, else their
 * extension.
 */
export function fileType(f: { type: string; name?: string }): string {
  const byExt = typeByExtension(f.name ?? '');
  if (byExt) return byExt;
  const t = f.type.toLowerCase().split(';', 1)[0].trim();
  if (MEDIA_TYPES.includes(t)) return t;
  if (t === 'image/jpg') return 'image/jpeg';
  if (t === 'audio/x-wav' || t === 'audio/wave') return 'audio/wav';
  if (t === 'audio/x-m4a') return 'audio/mp4';
  if (t && t !== 'application/octet-stream') return '';
  const ext = (f.name ?? '').toLowerCase().split('.').pop() ?? '';
  return EXT_TYPES[ext] ?? '';
}

/** The accepted type from a file's first bytes (magic numbers), or ''. */
export function sniffType(b: Uint8Array): string {
  const at = (sig: number[], off = 0) => sig.every((v, k) => b[off + k] === v);
  if (at([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a])) return 'image/png';
  if (at([0xff, 0xd8, 0xff])) return 'image/jpeg';
  if (at([0x47, 0x49, 0x46, 0x38])) return 'image/gif';
  if (at([0x52, 0x49, 0x46, 0x46]) && at([0x57, 0x45, 0x42, 0x50], 8)) return 'image/webp';
  if (at([0x25, 0x50, 0x44, 0x46, 0x2d])) return 'application/pdf';
  return '';
}

/**
 * The upload type of a file: a known accepted type as is (image/jpg →
 * image/jpeg); for an empty or generic type (application/octet-stream) the
 * first bytes decide, then the extension. '' = not accepted.
 */
export async function resolveType(f: Blob & { name?: string }): Promise<string> {
  const t = f.type.toLowerCase();
  if ((t && t !== 'application/octet-stream') || typeByExtension(f.name ?? '')) return fileType(f);
  try {
    const head = new Uint8Array(await f.slice(0, 16).arrayBuffer());
    const sniffed = sniffType(head);
    if (sniffed) return sniffed;
  } catch {
    /* unreadable: fall back to the extension */
  }
  return fileType(f);
}

/** One recording may be up to 20 minutes in the Responses API. */
export const MAX_AUDIO_SECONDS = 20 * 60;

/**
 * Read local audio metadata if the browser knows the codec. This is a
 * best-effort preflight, not a decoder or a security boundary: the upstream
 * API validates the actual duration. An unreadable file, or a browser slow
 * to produce metadata, must not prevent attaching otherwise valid audio.
 */
export async function audioDuration(file: Blob, mime: string): Promise<number | null> {
  if (typeof document === 'undefined' || typeof URL.createObjectURL !== 'function') return null;
  const audio = document.createElement('audio');
  if (!audio.canPlayType(mime)) return null;
  let url: string;
  try {
    url = URL.createObjectURL(new Blob([file], { type: mime }));
  } catch {
    return null;
  }
  return new Promise((resolve) => {
    const finish = () => {
      clearTimeout(timer);
      audio.removeEventListener('loadedmetadata', finish);
      audio.removeEventListener('error', finish);
      const duration = audio.duration;
      audio.removeAttribute('src');
      URL.revokeObjectURL(url);
      resolve(Number.isFinite(duration) && duration >= 0 ? duration : null);
    };
    const timer = setTimeout(finish, 2000);
    audio.preload = 'metadata';
    audio.addEventListener('loadedmetadata', finish);
    audio.addEventListener('error', finish);
    try {
      audio.src = url;
    } catch {
      finish();
    }
  });
}

/** `accept` value of the file pickers: the types and every extension. */
function acceptTypes(types: typeof TYPES): string {
  return [...types.map(([m]) => m), ...types.flatMap(([, , e]) => e.map((x) => '.' + x))].join(',');
}
export const ACCEPT = acceptTypes(TYPES);

/** Keep the existing picker behavior for documents, but offer native audio
 * and video only on models that can consume them. Guest MIME policy also
 * limits the file picker. Existing draft/history attachments still receive
 * a warning when changing to a model that cannot consume them.
 */
export function modelAccept(caps: ModelCaps | null, allowed?: readonly string[] | null): string {
  return acceptTypes(TYPES.filter(([mime, kind]) =>
    (!allowed?.length || allowed.includes(mime)) &&
    (kind !== 'audio' || !!caps?.audio) &&
    (kind !== 'video' || !!caps?.video),
  ));
}

/** Short label for a file chip ("CSV", "XLSX"), at most 5 characters. */
export function extLabel(name: string, mime = ''): string {
  let ext = extOf(name);
  if (!ext || ext.length > 5 || ext === name.toLowerCase()) ext = BY_MIME.get(mime)?.exts[0] ?? '';
  return ext.slice(0, 5).toUpperCase();
}

/** Icon family for a chip without a thumbnail. */
export function iconKind(mime: string): 'sheet' | 'code' | 'doc' {
  if (mime === 'text/csv' || mime === 'text/tab-separated-values' || mime === MIME_XLSX || mime === MIME_XLS) return 'sheet';
  if (mime.startsWith('text/x-') || mime === 'text/javascript' || mime === 'application/json' || mime === 'application/x-ndjson' ||
    mime === 'text/css' || mime === 'text/html' || mime === 'application/xml' || mime === 'application/yaml' || mime === 'application/toml') {
    return 'code';
  }
  return 'doc';
}

/** Short Korean name of the accepted kinds, for error messages. */
export const ACCEPTED_LABEL = '이미지, PDF, 오디오, MP4 동영상, 텍스트·코드 파일, 엑셀·워드·파워포인트';

/** Short Korean names of the kinds, in the attach button's tooltip. */
const KIND_LABEL: Record<AttachKind, string> = { image: '이미지', pdf: 'PDF', audio: '오디오', video: '동영상', text: '텍스트·코드', file: '오피스 파일' };

/**
 * Tooltip of the attach button: the kinds this model can use now, from the
 * same registry as ACCEPT, narrowed by `allowed` (the server's or the share
 * link's mime_types; empty = all), e.g. "파일 첨부 (이미지, PDF, 텍스트·코드)".
 * Office files count only with code execution on; when the model could
 * take them, a second line says so. Unknown caps: just "파일 첨부".
 */
export function attachTooltip(caps: ModelCaps | null, codeExecution: boolean, allowed: readonly string[] | null | undefined = [], mediaLimits?: Pick<Limits, 'audio_max_bytes' | 'video_max_bytes'> | null): string {
  if (!caps) return '파일 첨부';
  const offered = (k: AttachKind) => TYPES.some(([m, kind]) => kind === k && (!allowed?.length || allowed.includes(m)));
  const office = offered('file') && caps.code_execution && !!caps.attach?.container_files;
  const usable: Record<AttachKind, boolean> = {
    image: caps.images,
    pdf: caps.pdf,
    audio: !!caps.audio,
    video: !!caps.video,
    // Older servers do not report text support: text files go to every model.
    text: caps.attach?.text !== false,
    file: office && codeExecution,
  };
  const kinds = (Object.keys(KIND_LABEL) as AttachKind[]).filter((k) => usable[k] && offered(k));
  const lines = [kinds.length ? `파일 첨부 (${kinds.map((k) => KIND_LABEL[k]).join(', ')})` : '파일 첨부'];
  if (office && !codeExecution) lines.push('오피스 파일은 코드 실행을 켜면 첨부할 수 있습니다');
  if (kinds.includes('audio')) lines.push('오디오는 최대 20분');
  const limit = (server: number | undefined, model: number | undefined) =>
    server && model ? Math.min(server, model) : server || model || 0;
  const audioMax = kinds.includes('audio') ? limit(mediaLimits?.audio_max_bytes, caps.max_audio_bytes) : 0;
  const videoMax = kinds.includes('video') ? limit(mediaLimits?.video_max_bytes, caps.max_video_bytes) : 0;
  const mb = (n: number) => Number((n / (1 << 20)).toFixed(1)) + 'MB';
  if (audioMax && audioMax === videoMax) lines.push(`오디오·동영상은 파일당 최대 ${mb(audioMax)}`);
  else {
    if (audioMax) lines.push(`오디오는 파일당 최대 ${mb(audioMax)}`);
    if (videoMax) lines.push(`동영상은 파일당 최대 ${mb(videoMax)}`);
  }
  return lines.join('\n');
}
