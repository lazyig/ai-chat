// Incremental parser for text/event-stream (the subset the server uses:
// "event:" and "data:" fields, comments, blank-line terminated events).

export interface SSEEvent {
  /** The event name ("message" when the block has no "event:" line). */
  type: string;
  [key: string]: unknown;
}

/**
 * Returns a push/end pair. `push` takes decoded text chunks of any size
 * (events may be split anywhere); `end` flushes a final event that lacks its
 * trailing blank line. CR LF and lone CR line endings are accepted. Each
 * event's JSON data is spread into the result and the event name wins over
 * any "type" key inside the data.
 */
export function createSSEParser(onEvent: (ev: SSEEvent) => void) {
  let buf = '';
  // A chunk may end between the CR and LF of one CRLF: hold a trailing CR
  // back until the next chunk shows whether an LF follows.
  let pendingCR = false;

  const drain = () => {
    let idx: number;
    while ((idx = buf.indexOf('\n\n')) >= 0) {
      const block = buf.slice(0, idx);
      buf = buf.slice(idx + 2);
      const ev = parseBlock(block);
      if (ev) onEvent(ev);
    }
  };

  return {
    push(chunk: string) {
      let s = (pendingCR ? '\r' : '') + chunk;
      pendingCR = s.endsWith('\r');
      if (pendingCR) s = s.slice(0, -1);
      buf += s.replace(/\r\n?/g, '\n');
      drain();
    },
    end() {
      if (pendingCR) buf += '\n';
      pendingCR = false;
      drain();
      const rest = buf;
      buf = '';
      if (rest.trim()) {
        const ev = parseBlock(rest.replace(/\n+$/, ''));
        if (ev) onEvent(ev);
      }
    },
  };
}

export function parseBlock(block: string): SSEEvent | null {
  let name = 'message';
  const data: string[] = [];
  for (const line of block.split('\n')) {
    if (line.startsWith(':')) continue; // comment / keep-alive
    const colon = line.indexOf(':');
    const field = colon < 0 ? line : line.slice(0, colon);
    let value = colon < 0 ? '' : line.slice(colon + 1);
    if (value.startsWith(' ')) value = value.slice(1);
    if (field === 'event') name = value.trim() || 'message';
    else if (field === 'data') data.push(value);
  }
  if (data.length === 0) return null;
  try {
    const parsed: unknown = JSON.parse(data.join('\n'));
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return null;
    return { ...(parsed as Record<string, unknown>), type: name };
  } catch {
    return null;
  }
}
