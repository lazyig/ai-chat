// The bundle's build id against the server's.
import { describe, expect, it } from 'vitest';
import { buildDiffers, checkBuild } from './build';
import { ui } from './state/ui.svelte';

describe('build id', () => {
  it('buildDiffers ignores dev and unknown ids', () => {
    expect(buildDiffers('a', 'b')).toBe(true);
    expect(buildDiffers('a', 'a')).toBe(false);
    expect(buildDiffers('dev', 'b')).toBe(false);
    expect(buildDiffers('a', '')).toBe(false);
  });

  it('differs only when both ids are real', () => {
    expect(buildDiffers('a', 'b')).toBe(true);
    expect(buildDiffers('a', 'a')).toBe(false);
    expect(buildDiffers('dev', 'b')).toBe(false);
    expect(buildDiffers('a', '')).toBe(false);
    expect(buildDiffers('a', undefined)).toBe(false);
    ui.updateAvailable = false;
    checkBuild('anything'); // tests run with the 'dev' bundle id
    expect(ui.updateAvailable).toBe(false);
  });
});
