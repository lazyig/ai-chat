import { describe, expect, it } from 'vitest';
import { groupToolCalls, runningCall, toolSummary, type ToolCallPart } from './toolGroups';
import type { Part } from './types';

const call = (i: number, tool: string, status: ToolCallPart['status'] = 'done'): ToolCallPart => ({ i, type: 'tool_call', tool, status, input: { query: 'q' + i } });
const text = (i: number): Part => ({ i, type: 'text', text: 't' + i });

describe('groupToolCalls', () => {
  it('groups only runs of 2+ adjacent calls; a lone call stays single', () => {
    const parts: Part[] = [call(0, 'web_search'), call(1, 'web_fetch'), text(2), call(3, 'web_search'), text(4), call(5, 'web_search'), call(6, 'web_search'), call(7, 'web_search')];
    const out = groupToolCalls(parts);
    expect(out.map((b) => (b.kind === 'tools' ? 'G' + b.parts.length : b.part.type[0]))).toEqual(['G2', 't', 't', 't', 'G3']);
    expect(out.map((b) => b.key)).toEqual([0, 2, 3, 4, 5]);
  });
  it('leaves parts without calls alone', () => {
    expect(groupToolCalls([text(0)])).toEqual([{ kind: 'part', part: text(0), key: 0 }]);
    expect(groupToolCalls([])).toEqual([]);
  });
});

describe('toolSummary', () => {
  it('counts per tool and failures', () => {
    expect(toolSummary([call(0, 'web_search'), call(1, 'web_search', 'error'), call(2, 'web_fetch'), call(3, 'web_search'), call(4, 'web_search')])).toBe(
      '웹 검색 4회 · 페이지 1개 읽음 · 1개 오류',
    );
    expect(toolSummary([call(0, 'web_fetch'), call(1, 'web_fetch')])).toBe('페이지 2개 읽음');
    expect(toolSummary([call(0, 'code_execution'), call(1, 'web_search')])).toBe('웹 검색 1회 · 도구 1회');
  });
  it('finds the running call', () => {
    expect(runningCall([call(0, 'web_search'), call(1, 'web_search', 'running')])?.i).toBe(1);
    expect(runningCall([call(0, 'web_search')])).toBeUndefined();
  });
});
