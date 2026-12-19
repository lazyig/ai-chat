// PartsBuilder on a reactive ($state) message, as runTurn uses it: the
// message's parts start as null and the first part creates the array.
import { describe, expect, it } from 'vitest';
import { flushSync } from 'svelte';
import { PartsBuilder } from './parts';
import type { Message } from './types';

const row = (): Message => ({
  id: 'a', conversation_id: '', parent_id: null, role: 'assistant', content: '', provider: '', model: '', status: 'streaming', error: '',
  input_tokens: null, output_tokens: null, created_at: '', updated_at: '', parts: null,
});

/** A message read back through a $state array (the live proxied object). */
function liveMessage(): { m: Message; seen: () => string } {
  const view = $state<{ messages: Message[] }>({ messages: [] });
  view.messages.push(row());
  const m = view.messages[0];
  // What a component would render from the proxy.
  const shown = $derived((m.parts ?? []).map((p) => ('text' in p ? `${p.type}:${p.text}` : p.type)).join('|'));
  return { m, seen: () => shown };
}

describe('PartsBuilder on a $state message', () => {
  it('keeps the first streamed text chunk (parts was null)', () => {
    const { m, seen } = liveMessage();
    const b = new PartsBuilder(m);
    b.text(0, 'Here ');
    b.text(0, 'is ');
    b.text(0, 'a mock');
    flushSync();
    expect(m.content).toBe('Here is a mock');
    expect(m.parts).toHaveLength(1);
    expect(m.parts![0]).toMatchObject({ i: 0, type: 'text', text: 'Here is a mock' });
    expect(seen()).toBe('text:Here is a mock');
  });

  it('shows a tool call or thinking part that arrives first', () => {
    const { m, seen } = liveMessage();
    const b = new PartsBuilder(m);
    b.start(0, { type: 'tool_call', name: 'web_search' });
    flushSync();
    expect(m.parts).toHaveLength(1);
    expect(seen()).toBe('tool_call');
    b.text(1, 'answer');
    b.end(0, { i: 0, type: 'tool_call', name: 'web_search' } as never);
    flushSync();
    expect(m.parts!.map((p) => p.i)).toEqual([0, 1]);
    expect(seen()).toBe('tool_call|text:answer');
  });

  it('end() of a first part creates it visibly', () => {
    const { m, seen } = liveMessage();
    new PartsBuilder(m).end(0, { i: 0, type: 'sources', web: [] });
    flushSync();
    expect(m.parts).toHaveLength(1);
    expect(seen()).toBe('sources');
  });
});
