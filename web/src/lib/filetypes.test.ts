import { describe, expect, it } from 'vitest';
import { ACCEPT, modelAccept, attachTooltip, extLabel, extOf, fileType, iconKind, isContainerOnly, isTextType, kindOf, MIME_XLSX, resolveType, typeByExtension } from './filetypes';
import type { ModelCaps } from './types';

describe('attachment file types (docs 14)', () => {
  it('resolves text and office files by extension, whatever the browser says', () => {
    expect(fileType({ type: 'application/vnd.ms-excel', name: 'sales.csv' })).toBe('text/csv'); // Windows
    expect(fileType({ type: '', name: 'main.PY' })).toBe('text/x-python');
    expect(fileType({ type: 'text/x-python', name: 'a.py' })).toBe('text/x-python');
    expect(fileType({ type: 'application/octet-stream', name: 'b.xlsx' })).toBe(MIME_XLSX);
    expect(fileType({ type: 'application/vnd.ms-excel', name: 'old.xls' })).toBe('application/vnd.ms-excel');
    expect(fileType({ type: '', name: 'Dockerfile' })).toBe('text/plain');
    expect(fileType({ type: 'text/html', name: 'page.html' })).toBe('text/html');
    expect(fileType({ type: 'application/msword', name: 'a.doc' })).toBe('');
    expect(fileType({ type: 'application/zip', name: 'a.zip' })).toBe('');
    expect(fileType({ type: 'image/svg+xml', name: 'a.svg' })).toBe('');
    // Images and PDFs keep their rules.
    expect(fileType({ type: 'image/png', name: 'x.png' })).toBe('image/png');
    expect(fileType({ type: '', name: 'a.PDF' })).toBe('application/pdf');
    expect(fileType({ type: 'image/png' })).toBe('image/png');
    expect(fileType({ type: 'image/heic', name: 'a.heic' })).toBe('');
    expect(fileType({ type: 'audio/x-m4a', name: 'voice.m4a' })).toBe('audio/mp4');
    expect(fileType({ type: '', name: 'clip.MP4' })).toBe('video/mp4');
    expect(fileType({ type: 'audio/webm', name: 'voice.webm' })).toBe('audio/webm');
    expect(fileType({ type: 'audio/webm;codecs=opus', name: 'voice.webm' })).toBe('audio/webm');
    expect(fileType({ type: 'video/webm', name: 'clip.webm' })).toBe('');
  });

  it('resolveType: an extension beats an empty or generic type', async () => {
    expect(await resolveType(new File(['a,b\n'], 'd.csv', { type: '' }))).toBe('text/csv');
    expect(await resolveType(new File(['PK'], 'd.docx', { type: 'application/octet-stream' }))).toBe(
      'application/vnd.openxmlformats-officedocument.wordprocessingml.document',
    );
  });

  it('kinds, labels and the picker accept list', () => {
    expect(kindOf('text/csv')).toBe('text');
    expect(kindOf(MIME_XLSX)).toBe('file');
    expect(kindOf('image/gif')).toBe('image');
    expect(kindOf('application/zip')).toBe('');
    expect(kindOf('audio/mp4')).toBe('audio');
    expect(kindOf('video/mp4')).toBe('video');
    expect(isTextType('application/json') && isContainerOnly(MIME_XLSX) && !isContainerOnly('text/csv')).toBe(true);
    expect(extOf('a.tar.GZ')).toBe('gz');
    expect(extOf('.env')).toBe('env');
    expect(extOf('dir/.gitignore')).toBe('gitignore');
    expect(typeByExtension('.env')).toBe('text/plain');
    expect(typeByExtension('.gitignore')).toBe('text/plain');
    expect(fileType({ type: '', name: '.env' })).toBe('text/plain');
    expect(extLabel('.env')).toBe('ENV');
    expect(typeByExtension('x.png')).toBe('');
    expect(extLabel('sales.xlsx')).toBe('XLSX');
    expect(extLabel('notes', 'text/markdown')).toBe('MD');
    expect(extLabel('weird.verylongext', 'text/plain')).toBe('TXT');
    expect(iconKind('text/csv')).toBe('sheet');
    expect(iconKind('text/x-go')).toBe('code');
    expect(iconKind('text/plain')).toBe('doc');
    for (const t of ['.csv', '.xlsx', '.py', 'text/csv', MIME_XLSX, 'image/png', '.pdf']) expect(ACCEPT.split(',')).toContain(t);
  });

  it('attach tooltip lists the kinds this model can use now', () => {
    const caps = (o: Partial<ModelCaps> = {}): ModelCaps => ({
      images: true, pdf: true, gif: false, thinking_display: false, efforts: [], web_search: false, web_fetch: false, code_execution: true,
      attach: { text: true, container_files: true }, ...o,
    });
    expect(attachTooltip(caps(), true)).toBe('파일 첨부 (이미지, PDF, 텍스트·코드, 오피스 파일)');
    expect(attachTooltip(caps(), false)).toBe('파일 첨부 (이미지, PDF, 텍스트·코드)\n오피스 파일은 코드 실행을 켜면 첨부할 수 있습니다');
    expect(attachTooltip(caps({ code_execution: false }), true)).toBe('파일 첨부 (이미지, PDF, 텍스트·코드)');
    expect(attachTooltip(caps({ pdf: false, attach: undefined }), true)).toBe('파일 첨부 (이미지, 텍스트·코드)');
    // A share link that allows only images and PDFs.
    expect(attachTooltip(caps(), false, ['image/png', 'image/jpeg', 'application/pdf'])).toBe('파일 첨부 (이미지, PDF)');
    expect(attachTooltip(caps({ images: false, pdf: false, attach: { text: false, container_files: false } }), true)).toBe('파일 첨부');
    expect(attachTooltip(caps({ audio: true, video: true }), true, [], { audio_max_bytes: 32 << 20, video_max_bytes: 32 << 20 })).toBe('파일 첨부 (이미지, PDF, 오디오, 동영상, 텍스트·코드, 오피스 파일)\n오디오는 최대 20분\n오디오·동영상은 파일당 최대 32MB');
    expect(attachTooltip(caps({ audio: true, video: true }), true, [], { audio_max_bytes: 100 << 20, video_max_bytes: 256 << 20 })).toContain('오디오는 파일당 최대 100MB\n동영상은 파일당 최대 256MB');
    expect(attachTooltip(null, true)).toBe('파일 첨부');
    expect(modelAccept(caps()).split(',')).not.toContain('audio/mpeg');
    expect(modelAccept(caps({ audio: true })).split(',')).toContain('.mp3');
    expect(modelAccept(caps({ audio: true })).split(',')).not.toContain('.mp4');
    expect(modelAccept(caps({ video: true })).split(',')).toContain('.mp4');
    expect(modelAccept(caps({ audio: true, video: true }), ['image/png']).split(',')).toEqual(['image/png', '.png']);
  });
});
