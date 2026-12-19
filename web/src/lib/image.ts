// Client-side image preprocessing before upload (design 3.1): the server
// stores files as they come and never decodes pixels, so large images are
// scaled here (long side 2000px) and GIFs become a PNG of their first frame.

export const MAX_SIDE = 2000;
/** Images above this many bytes are re-encoded even when small enough in pixels. */
export const RESIZE_BYTES = 4 << 20;

/** Target size: fits the long side into `max`, keeping the aspect ratio (never upscales). */
export function fitSize(w: number, h: number, max = MAX_SIDE): { width: number; height: number; scaled: boolean } {
  const long = Math.max(w, h);
  if (long <= max || long <= 0) return { width: w, height: h, scaled: false };
  const k = max / long;
  return { width: Math.max(1, Math.round(w * k)), height: Math.max(1, Math.round(h * k)), scaled: true };
}

/** Whether an image must be re-encoded before upload. */
export function needsProcessing(type: string, w: number, h: number, bytes: number): boolean {
  return type === 'image/gif' || Math.max(w, h) > MAX_SIDE || bytes > RESIZE_BYTES;
}

/** Output type: PNG for GIF frames, WebP when there is transparency, else JPEG. */
export function outputType(sourceType: string, alpha: boolean): string {
  if (sourceType === 'image/gif') return 'image/png';
  return alpha ? 'image/webp' : 'image/jpeg';
}

const EXT_OF: Record<string, string> = { 'image/png': 'png', 'image/jpeg': 'jpg', 'image/webp': 'webp' };

/** "photo.heic.png" style renames are avoided: replaces the extension. */
export function renameFor(name: string, type: string): string {
  const ext = EXT_OF[type];
  if (!ext) return name;
  const base = name.replace(/\.[^./\\]{1,8}$/, '') || 'image';
  return `${base}.${ext}`;
}

function hasAlpha(data: Uint8ClampedArray): boolean {
  for (let k = 3; k < data.length; k += 4) if (data[k] < 255) return true;
  return false;
}

export interface Prepared {
  blob: Blob;
  name: string;
  type: string;
}

/**
 * Returns the bytes to upload for an image: the original when it is small
 * enough, otherwise a re-encoded copy. Falls back to the original file
 * when the browser cannot decode it (the server still checks the header).
 */
export async function prepareImage(file: File, type: string): Promise<Prepared> {
  const original = { blob: file, name: file.name || 'image', type };
  if (typeof createImageBitmap !== 'function' || typeof OffscreenCanvas === 'undefined') return original;
  let bmp: ImageBitmap;
  try {
    bmp = await createImageBitmap(file);
  } catch {
    return original;
  }
  try {
    if (!needsProcessing(type, bmp.width, bmp.height, file.size)) return original;
    const { width, height } = fitSize(bmp.width, bmp.height);
    const canvas = new OffscreenCanvas(width, height);
    const ctx = canvas.getContext('2d');
    if (!ctx) return original;
    ctx.drawImage(bmp, 0, 0, width, height);
    const alpha = type !== 'image/jpeg' && hasAlpha(ctx.getImageData(0, 0, width, height).data);
    const out = outputType(type, alpha);
    const blob = await canvas.convertToBlob(out === 'image/png' ? { type: out } : { type: out, quality: 0.9 });
    // The browser may not support the requested encoder (it then returns PNG).
    const actual = blob.type || out;
    return { blob, name: renameFor(original.name, actual), type: actual };
  } catch {
    return original;
  } finally {
    bmp.close();
  }
}
