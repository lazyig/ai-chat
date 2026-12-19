import { describe, expect, it } from 'vitest';
import { createSSEParser, type SSEEvent } from './sse';

function run(chunks: string[]): SSEEvent[] {
  const out: SSEEvent[] = [];
  const p = createSSEParser((e) => out.push(e));
  for (const c of chunks) p.push(c);
  p.end();
  return out;
}

/** Splits text into chunks at every position, to catch boundary bugs. */
function allSplits(text: string): string[][] {
  const res: string[][] = [];
  for (let i = 1; i < text.length; i++) res.push([text.slice(0, i), text.slice(i)]);
  return res;
}

describe('SSE parser', () => {
  const stream = 'event: message\ndata: {"a":1}\n\n: keep-alive\n\nevent: delta\ndata: {"text":"hi"}\n\nevent: done\ndata: {"ok":true}\n\n';
  const expected = [
    { type: 'message', a: 1 },
    { type: 'delta', text: 'hi' },
    { type: 'done', ok: true },
  ];

  it('parses events and skips comments', () => {
    expect(run([stream])).toEqual(expected);
  });

  it('handles events split at any position', () => {
    for (const chunks of allSplits(stream)) expect(run(chunks)).toEqual(expected);
  });

  it('handles one character per chunk', () => {
    expect(run(stream.split(''))).toEqual(expected);
  });

  it('accepts CRLF and CR line endings, split anywhere', () => {
    const crlf = stream.replace(/\n/g, '\r\n');
    expect(run([crlf])).toEqual(expected);
    for (const chunks of allSplits(crlf)) expect(run(chunks)).toEqual(expected);
    expect(run([stream.replace(/\n/g, '\r')])).toEqual(expected);
  });

  it('joins multi-line data with newlines', () => {
    expect(run(['event: delta\ndata: {"text":\ndata: "a\\nb"}\n\n'])).toEqual([{ type: 'delta', text: 'a\nb' }]);
  });

  it('flushes a final event without the trailing blank line', () => {
    expect(run(['event: done\ndata: {"x":2}'])).toEqual([{ type: 'done', x: 2 }]);
    expect(run(['event: done\ndata: {"x":2}\n'])).toEqual([{ type: 'done', x: 2 }]);
  });

  it('lets the event name win over a "type" key in the data', () => {
    expect(run(['event: error\ndata: {"type":"done","error":"boom"}\n\n'])).toEqual([{ type: 'error', error: 'boom' }]);
  });

  it('defaults the name to "message" and ignores invalid JSON', () => {
    expect(run(['data: {"k":1}\n\ndata: not json\n\nevent: x\n\n'])).toEqual([{ type: 'message', k: 1 }]);
  });

  it('decodes multibyte UTF-8 split across network chunks', () => {
    const bytes = new TextEncoder().encode('event: delta\ndata: {"text":"한글 😀"}\n\n');
    for (let i = 1; i < bytes.length; i++) {
      const out: SSEEvent[] = [];
      const p = createSSEParser((e) => out.push(e));
      const dec = new TextDecoder();
      p.push(dec.decode(bytes.slice(0, i), { stream: true }));
      p.push(dec.decode(bytes.slice(i), { stream: true }));
      p.push(dec.decode());
      p.end();
      expect(out).toEqual([{ type: 'delta', text: '한글 😀' }]);
    }
  });
});
