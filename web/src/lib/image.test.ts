import { describe, expect, it } from 'vitest';
import { fitSize, needsProcessing, outputType, renameFor } from './image';

describe('image preprocessing rules', () => {
  it('fits the long side into 2000px without upscaling', () => {
    expect(fitSize(4000, 3000)).toEqual({ width: 2000, height: 1500, scaled: true });
    expect(fitSize(1000, 5000)).toEqual({ width: 400, height: 2000, scaled: true });
    expect(fitSize(1200, 800)).toEqual({ width: 1200, height: 800, scaled: false });
  });

  it('re-encodes large, oversized and GIF images only', () => {
    expect(needsProcessing('image/png', 1000, 1000, 1 << 20)).toBe(false);
    expect(needsProcessing('image/png', 2001, 10, 100)).toBe(true);
    expect(needsProcessing('image/jpeg', 1000, 1000, (4 << 20) + 1)).toBe(true);
    expect(needsProcessing('image/gif', 10, 10, 100)).toBe(true);
  });

  it('picks PNG for GIF frames, WebP with alpha, else JPEG', () => {
    expect(outputType('image/gif', true)).toBe('image/png');
    expect(outputType('image/png', true)).toBe('image/webp');
    expect(outputType('image/png', false)).toBe('image/jpeg');
  });

  it('renames the extension', () => {
    expect(renameFor('photo.png', 'image/jpeg')).toBe('photo.jpg');
    expect(renameFor('anim.gif', 'image/png')).toBe('anim.png');
  });
});
