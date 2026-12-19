// The image lightbox (one per app; the component is loaded on first use).
import type { AttachmentMeta } from '../types';

class LightboxState {
  images = $state<AttachmentMeta[]>([]);
  index = $state(0);
  open = $state(false);

  show(images: AttachmentMeta[], index: number) {
    if (!images.length) return;
    this.images = images;
    this.index = Math.max(0, Math.min(index, images.length - 1));
    this.open = true;
  }

  close() {
    this.open = false;
  }

  step(d: number) {
    const n = this.images.length;
    if (n > 1) this.index = (this.index + d + n) % n;
  }
}

export const lightbox = new LightboxState();
