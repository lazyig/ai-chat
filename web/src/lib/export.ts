// Conversation export: Markdown text for the clipboard or a .md download.
import { api } from './api';
import { textProjection } from './parts';
import type { Conversation, Message } from './types';

/** Fetches every message of a conversation (following `before` pages). */
export async function fetchAllMessages(id: string): Promise<{ conversation: Conversation; messages: Message[] }> {
  let d = await api.getConversation(id, { limit: 200 });
  const conversation = d.conversation;
  let messages = d.messages;
  for (let guard = 0; d.has_more_before && messages.length && guard < 1000; guard++) {
    d = await api.getConversation(id, { limit: 200, before: messages[0].id });
    if (d.messages.length === 0) break;
    messages = [...d.messages, ...messages];
  }
  return { conversation, messages };
}

export function conversationMarkdown(c: Conversation, messages: Message[], modelLabel: (provider: string, model: string) => string): string {
  const out: string[] = [`# ${c.title || '새 대화'}`, ''];
  const when = new Date(c.created_at);
  if (!Number.isNaN(when.getTime())) out.push(`_${when.toLocaleString('ko-KR')}_`, '');
  if (c.system_prompt) out.push('> **시스템 프롬프트**', ...c.system_prompt.split('\n').map((l) => '> ' + l), '');
  for (const m of messages) {
    if (m.role === 'system') continue;
    if (m.role === 'user') out.push('## 사용자', '');
    else out.push(`## ${m.model ? modelLabel(m.provider, m.model) : '어시스턴트'}`, '');
    out.push(textProjection(m) || '_(내용 없음)_', '');
    if (m.role === 'assistant' && m.status === 'interrupted') out.push('_(중단됨)_', '');
    if (m.role === 'assistant' && m.status === 'error') out.push(`_(오류: ${m.error || '알 수 없음'})_`, '');
  }
  return out.join('\n').trimEnd() + '\n';
}

/** A file name from the title (keeps Hangul, drops characters file systems reject). */
export function exportFileName(c: Conversation): string {
  const base = (c.title || '대화').replace(/[\\/:*?"<>|\u0000-\u001f]+/g, ' ').replace(/\s+/g, ' ').trim().slice(0, 80) || '대화';
  return base + '.md';
}

export function downloadText(name: string, text: string, type = 'text/markdown;charset=utf-8') {
  const url = URL.createObjectURL(new Blob([text], { type }));
  const a = document.createElement('a');
  a.href = url;
  a.download = name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10_000);
}
