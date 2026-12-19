import { describe, expect, it } from 'vitest';
import { clipboardHTML } from './copyAnswer';

describe('clipboardHTML', () => {
  it('renders the sanitized Markdown without code headers, buttons, classes or data attributes', () => {
    const html = clipboardHTML('# Title\n\nSome **bold** [link](https://ex.com)\n\n```js\nlet a = 1;\n```\n\n<img src=x onerror=alert(1)>');
    expect(html).toContain('<h1>Title</h1>');
    expect(html).toContain('<strong>bold</strong>');
    expect(html).toContain('href="https://ex.com"');
    expect(html).toContain('<pre><code>');
    expect(html).toContain('let a = 1;');
    expect(html).not.toContain('<button');
    expect(html).not.toContain('복사');
    expect(html).not.toContain('class=');
    expect(html).not.toContain('data-');
    expect(html).not.toContain('onerror');
  });
});
