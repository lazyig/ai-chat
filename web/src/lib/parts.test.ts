import { describe, expect, it } from 'vitest';
import { answerMarkdown, displayParts, hasVisibleOutput, mdLinkText, mdURL, messageSources, PartsBuilder, textProjection } from './parts';
import type { Message, Part } from './types';

describe('hasVisibleOutput', () => {
  it('text, code, code output and files are visible; thinking/tool calls/sources are not', () => {
    expect(hasVisibleOutput('hi', null)).toBe(true);
    expect(hasVisibleOutput('  \n', null)).toBe(false);
    expect(hasVisibleOutput('', [{ i: 0, type: 'thinking', text: 'hmm' }])).toBe(false);
    expect(hasVisibleOutput('', [{ i: 0, type: 'tool_call', tool: 'web_search', status: 'done' }])).toBe(false);
    expect(hasVisibleOutput('', [{ i: 0, type: 'sources', web: [{ url: 'https://a', title: 'a' }] }])).toBe(false);
    expect(hasVisibleOutput('', [{ i: 0, type: 'code', language: 'python', code: 'print(1)', status: 'done' }])).toBe(true);
    // A run stopped before its code arrived shows nothing.
    expect(hasVisibleOutput('', [{ i: 0, type: 'code', language: 'bash', code: ' ', status: 'incomplete' }])).toBe(false);
    // A code result counts with output, files or a non-error outcome.
    expect(hasVisibleOutput('', [{ i: 0, type: 'code_result', code_i: 0, outcome: 'error', error_code: 'unavailable' }])).toBe(false);
    expect(hasVisibleOutput('', [{ i: 0, type: 'code_result', code_i: 0, outcome: 'timeout', stderr: ' ' }])).toBe(false);
    expect(hasVisibleOutput('', [{ i: 0, type: 'code_result', code_i: 0, outcome: 'error', stderr: 'boom' }])).toBe(true);
    expect(hasVisibleOutput('', [{ i: 0, type: 'code_result', code_i: 0, outcome: 'ok' }])).toBe(true);
    expect(hasVisibleOutput('', [{ i: 0, type: 'code_result', code_i: 0, outcome: 'timeout', files: ['g'] }])).toBe(true);
    expect(hasVisibleOutput('', [{ i: 0, type: 'file', attachment_id: 'x' }])).toBe(true);
    expect(hasVisibleOutput('', null, 1)).toBe(true);
  });
});

describe('textProjection', () => {
  it('drops thinking, keeps text, code with output, sources (http only) and attachments', () => {
    const parts: Part[] = [
      { i: 0, type: 'thinking', text: 'secret reasoning' },
      { i: 1, type: 'text', text: 'Here:' },
      { i: 2, type: 'code', language: 'python', code: 'print(1)\n', status: 'done' },
      { i: 3, type: 'code_result', code_i: 2, stdout: '1\n', stderr: '', return_code: 0, outcome: 'ok', truncated: false },
      { i: 4, type: 'sources', web: [{ url: 'https://ex.com/a', title: 'Ex' }, { url: 'javascript:alert(1)', title: 'bad' }] },
    ];
    const t = textProjection({ content: 'Here:', parts, attachments: [{ id: 'a', filename: 'r.pdf', mime_type: 'application/pdf', size_bytes: 1, width: null, height: null }] });
    expect(t).not.toContain('secret');
    expect(t).toContain('Here:');
    expect(t).toContain('```python\nprint(1)\n```');
    expect(t).toContain('출력:\n```\n1\n```');
    expect(t).toContain('1. [Ex](<https://ex.com/a>)');
    expect(t).not.toContain('javascript:');
    expect(t).toContain('[첨부: r.pdf]');
  });

  it('names generated files of an assistant message (code results and file parts)', () => {
    const png = { id: 'g1', filename: 'plot.png', mime_type: 'image/png', size_bytes: 9, width: 10, height: 10 };
    const csv = { id: 'g2', filename: 'data.csv', mime_type: 'text/csv', size_bytes: 9, width: null, height: null };
    const extra = { id: 'g3', filename: 'other.txt', mime_type: 'text/plain', size_bytes: 1, width: null, height: null };
    const parts: Part[] = [
      { i: 0, type: 'code', language: 'bash', code: 'python3 plot.py', status: 'done', tool: 'bash' },
      { i: 1, type: 'code_result', code_i: 0, stdout: 'ok', outcome: 'ok', files: ['g1'] },
      { i: 2, type: 'file', attachment_id: 'g2' },
      { i: 3, type: 'code', language: 'plaintext', code: '', status: 'done', tool: 'text_editor', command: 'view', path: '/tmp/x' },
    ];
    const t = textProjection({ role: 'assistant', content: '', parts, attachments: [png, csv, extra] });
    expect(t).toContain('```bash\npython3 plot.py\n```');
    expect(t).toContain('[생성 파일: plot.png]');
    expect(t).toContain('[생성 파일: data.csv]');
    expect(t).toContain('[생성 파일: other.txt]'); // not referenced by a part: listed at the end
    expect(t).not.toContain('[첨부:');
    expect(t).not.toContain('```plaintext'); // an empty (view) code part is skipped
  });

  it('text-only rows use content; output is capped at 64 KiB', () => {
    expect(textProjection({ content: 'plain', parts: null })).toBe('plain');
    expect(textProjection({ content: 'x'.repeat(70000), parts: null }).length).toBeLessThanOrEqual(65537);
  });
});

describe('displayParts', () => {
  const text = (i: number, t: string): Part => ({ i, type: 'text', text: t });
  const search = (i: number): Part => ({ i, type: 'tool_call', tool: 'web_search', status: 'done' });
  const sources = (i: number): Part => ({ i, type: 'sources', web: [{ url: 'https://ex.com', title: 'Ex' }] });

  it('joins text split at citations, also around a sources part, in index order', () => {
    const parts = [text(4, ' |\n'), text(1, '| a | '), sources(3), { ...text(2, '**1**'), cites: [{ end: 5, web: [0] }] } as Part];
    expect(displayParts(parts)).toEqual([{ i: 1, type: 'text', text: '| a | **1** |\n' }]);
    expect(parts.map((p) => p.i)).toEqual([4, 1, 3, 2]); // the message itself is unchanged
    expect(parts[1]).toEqual(text(1, '| a | '));
  });

  it('keeps text apart across a gap in the indexes (a call that is not shown)', () => {
    expect(displayParts([text(0, 'a'), text(1, 'b'), text(3, '## c')])).toEqual([text(0, 'ab'), text(3, '## c')]);
  });

  it('keeps text apart that a tool call, code or thinking separates', () => {
    const parts = [text(0, 'a'), search(1), sources(2), text(3, 'b'), { i: 4, type: 'thinking', text: 't' } as Part, text(5, 'c'), text(6, 'd')];
    expect(displayParts(parts).map((p) => (p.type === 'text' ? p.text : p.type))).toEqual(['a', 'tool_call', 'sources', 'b', 'thinking', 'cd']);
  });
});

describe('answerMarkdown (응답 복사)', () => {
  it('keeps a table whose cells carry citations in one piece, with the sources', () => {
    const t = answerMarkdown({
      role: 'assistant', content: '', attachments: [],
      parts: [
        { i: 0, type: 'text', text: '| a | b |\n|---|---|\n| x | ' },
        { i: 1, type: 'text', text: '**1**' },
        { i: 2, type: 'sources', web: [{ url: 'https://ex.com', title: 'Ex' }] },
        { i: 3, type: 'text', text: ' |\n| y | 2 |' },
      ],
    });
    expect(t).toBe('| a | b |\n|---|---|\n| x | **1** |\n| y | 2 |\n\n출처:\n1. [Ex](<https://ex.com>)');
  });

  it('copies the whole answer: code runs, files and sources, no thinking, no overall cap', () => {
    const parts: Part[] = [
      { i: 0, type: 'thinking', text: 'secret' },
      { i: 1, type: 'text', text: 'Run:' },
      { i: 2, type: 'code', language: 'python', code: 'print(2)', status: 'done' },
      { i: 3, type: 'code_result', code_i: 2, stdout: '2\n', outcome: 'ok' },
      { i: 4, type: 'sources', web: [{ url: 'https://ex.com', title: 'Ex' }] },
      { i: 5, type: 'text', text: 'x'.repeat(70000) },
    ];
    const t = answerMarkdown({ role: 'assistant', content: 'Run:', parts, attachments: [] });
    expect(t).not.toContain('secret');
    expect(t).toContain('```python\nprint(2)\n```');
    expect(t).toContain('출력:\n```\n2\n```');
    expect(t).toContain('출처:\n1. [Ex](<https://ex.com>)');
    expect(t.length).toBeGreaterThan(70000);
  });

  it('a user message copies its text as typed', () => {
    expect(answerMarkdown({ role: 'user', content: '  hi\n', parts: null, attachments: [{ id: 'a', filename: 'a.png', mime_type: 'image/png', size_bytes: 1, width: 1, height: 1 }] })).toBe('  hi\n');
  });
});

describe('PartsBuilder', () => {
  const m = (): Message => ({
    id: 'a', conversation_id: '', parent_id: null, role: 'assistant', content: '', provider: '', model: '', status: 'streaming', error: '',
    input_tokens: null, output_tokens: null, created_at: '', updated_at: '', parts: null,
  });

  it('keeps content and parts in sync, ordered by index', () => {
    const msg = m();
    const b = new PartsBuilder(msg);
    b.text(2, 'world');
    b.start(0, { type: 'thinking' });
    b.delta(0, 'think');
    b.text(2, '!');
    b.end(1, { i: 1, type: 'sources', web: [] });
    expect(msg.content).toBe('world!');
    expect(msg.parts!.map((p) => p.i)).toEqual([0, 1, 2]);
    expect(msg.parts![2]).toEqual({ i: 2, type: 'text', text: 'world!' });
  });

  it('older servers (no index) only grow the content', () => {
    const msg = m();
    new PartsBuilder(msg).text(undefined, 'hi');
    expect(msg.content).toBe('hi');
    expect(msg.parts).toBeNull();
  });
});

describe('messageSources', () => {
  it('merges sources parts (http/https only, deduplicated), queries and the suggestion flag', () => {
    const parts: Part[] = [
      { i: 0, type: 'tool_call', tool: 'web_search', input: { query: 'q' }, status: 'done' },
      { i: 1, type: 'sources', web: [{ url: 'https://a.example/', title: 'A' }, { url: 'javascript:alert(1)', title: 'x' }] },
      { i: 2, type: 'text', text: 'answer', cites: [{ end: 6, web: [0] }] },
      { i: 3, type: 'sources', web: [{ url: 'https://a.example/', title: 'A again' }, { url: 'http://b.example/', title: 'B' }], search_queries: ['q1', 'q1', 'q2'], suggestion_ref: 0 },
    ];
    const s = messageSources(parts);
    expect(s.web.map((w) => w.url)).toEqual(['https://a.example/', 'http://b.example/']);
    expect(s.web[0].title).toBe('A');
    expect(s.queries).toEqual(['q1', 'q2']);
    expect(s.suggestion).toBe(true);
    expect(messageSources(null)).toEqual({ web: [], queries: [], suggestion: false });
  });

  it('a search turn streams into parts: tool call updated in place, sources inserted, text cites kept', () => {
    const m = { content: '', parts: null } as unknown as Message;
    const b = new PartsBuilder(m);
    b.start(0, { type: 'tool_call', tool: 'web_search', status: 'running' });
    b.end(0, { i: 0, type: 'tool_call', tool: 'web_search', input: { query: 'nobel' }, status: 'running' });
    b.end(0, { i: 0, type: 'tool_call', tool: 'web_search', input: { query: 'nobel' }, status: 'done' });
    b.end(1, { i: 1, type: 'sources', web: [{ url: 'https://n.example/', title: 'N' }] });
    b.text(2, 'Halzen');
    b.end(2, { i: 2, type: 'text', text: 'Halzen', cites: [{ end: 6, web: [0] }] });
    expect(m.parts!.map((p) => p.type)).toEqual(['tool_call', 'sources', 'text']);
    expect((m.parts![0] as Extract<Part, { type: 'tool_call' }>).status).toBe('done');
    expect((m.parts![2] as Extract<Part, { type: 'text' }>).cites).toEqual([{ end: 6, web: [0] }]);
    expect(m.content).toBe('Halzen');
    expect(hasVisibleOutput(m.content, m.parts)).toBe(true);
    expect(textProjection(m)).toContain('출처:\n1. [N](<https://n.example/>)');
  });
});

describe('markdown source links', () => {
  it('escapes link text and wraps URLs', () => {
    expect(mdLinkText('a [b] (c) `d` \\e\nf')).toBe('a \\[b\\] \\(c\\) \\`d\\` \\\\e f');
    expect(mdURL('https://x.example/a b(c)<d>')).toBe('<https://x.example/a%20b%28c%29%3Cd%3E>');
    const t = textProjection({ content: '', parts: [{ i: 0, type: 'text', text: 'x' }, { i: 1, type: 'sources', web: [{ url: 'https://w.example/(p)', title: 'T [1]' }] }] });
    expect(t).toContain('1. [T \\[1\\]](<https://w.example/%28p%29>)');
  });
});
