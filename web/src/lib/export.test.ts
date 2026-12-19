import { describe, expect, it } from 'vitest';
import { conversationMarkdown } from './export';
import type { Conversation } from './types';

describe('export', () => {
  it('uses the projection (attachments, no thinking)', () => {
    const c: Conversation = { id: 'c', title: 'T', provider: '', model: '', created_at: '2026-01-01T00:00:00Z', updated_at: '' };
    const base = { conversation_id: 'c', parent_id: null, provider: '', model: '', status: 'complete' as const, error: '', input_tokens: null, output_tokens: null, created_at: '', updated_at: '' };
    const md = conversationMarkdown(
      c,
      [
        { ...base, id: 'u', role: 'user', content: '', attachments: [{ id: 'f', filename: 'cat.png', mime_type: 'image/png', size_bytes: 1, width: 1, height: 1 }] },
        { ...base, id: 'a', role: 'assistant', content: 'A cat.', parts: [{ i: 0, type: 'thinking', text: 'hidden' }, { i: 1, type: 'text', text: 'A cat.' }] },
      ],
      () => 'M',
    );
    expect(md).toContain('[첨부: cat.png]');
    expect(md).toContain('A cat.');
    expect(md).not.toContain('hidden');
  });
});
