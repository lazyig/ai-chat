// Attachment types (docs/multimodal-design.md 14), mirroring the server's
// registry (internal/blob/types.go): images and PDFs as before; text files
// (data, markup, source code) go to every model as text documents; office
// files (xlsx, xls, docx, pptx) are usable only with code execution.
// Browsers report text/office types inconsistently (.csv as
// application/vnd.ms-excel on Windows, .py as '' or text/x-python), so the
// client resolves them by extension and declares the type; the server
// checks the content (UTF-8 text, ZIP/OOXML structure, CFB header).

import type { ModelCaps } from './types';

export type AttachKind = 'image' | 'pdf' | 'text' | 'file';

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
/** Types recognized by their MIME type or magic bytes (images, PDF). */
export const MEDIA_TYPES = [...IMAGE_TYPES, 'application/pdf'];

const EXT_TYPES: Record<string, string> = {
  png: 'image/png',
  jpg: 'image/jpeg',
  jpeg: 'image/jpeg',
  webp: 'image/webp',
  gif: 'image/gif',
  pdf: 'application/pdf',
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
  const t = f.type.toLowerCase();
  if (MEDIA_TYPES.includes(t)) return t;
  if (t === 'image/jpg') return 'image/jpeg';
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

/** `accept` value of the file pickers: the types and every extension. */
export const ACCEPT = [...TYPES.map(([m]) => m), ...TYPES.flatMap(([, , e]) => e.map((x) => '.' + x))].join(',');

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
export const ACCEPTED_LABEL = '이미지, PDF, 텍스트·코드 파일, 엑셀·워드·파워포인트';

/** Short Korean names of the kinds, in the attach button's tooltip. */
const KIND_LABEL: Record<AttachKind, string> = { image: '이미지', pdf: 'PDF', text: '텍스트·코드', file: '오피스 파일' };

/**
 * Tooltip of the attach button: the kinds this model can use now, from the
 * same registry as ACCEPT, narrowed by `allowed` (the server's or the share
 * link's mime_types; empty = all), e.g. "파일 첨부 (이미지, PDF, 텍스트·코드)".
 * Office files count only with code execution on; when the model could
 * take them, a second line says so. Unknown caps: just "파일 첨부".
 */
export function attachTooltip(caps: ModelCaps | null, codeExecution: boolean, allowed: readonly string[] | null | undefined = []): string {
  if (!caps) return '파일 첨부';
  const offered = (k: AttachKind) => TYPES.some(([m, kind]) => kind === k && (!allowed?.length || allowed.includes(m)));
  const office = offered('file') && caps.code_execution && !!caps.attach?.container_files;
  const usable: Record<AttachKind, boolean> = {
    image: caps.images,
    pdf: caps.pdf,
    // Older servers do not report text support: text files go to every model.
    text: caps.attach?.text !== false,
    file: office && codeExecution,
  };
  const kinds = (Object.keys(KIND_LABEL) as AttachKind[]).filter((k) => usable[k] && offered(k));
  const lines = [kinds.length ? `파일 첨부 (${kinds.map((k) => KIND_LABEL[k]).join(', ')})` : '파일 첨부'];
  if (office && !codeExecution) lines.push('오피스 파일은 코드 실행을 켜면 첨부할 수 있습니다');
  return lines.join('\n');
}
