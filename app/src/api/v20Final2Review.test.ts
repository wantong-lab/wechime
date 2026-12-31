import { describe, expect, it } from 'vitest';
import { CoreApiError, parseCoreError, sanitizeCoreErrorMessage } from './client';

describe('v2.0 final-2 review: internal field names never reach user prompts', () => {
  it('maps noise keyword limit errors to concise Chinese copy', () => {
    const wire = parseCoreError(
      'HTTP 400: {"code":"BAD_REQUEST","error":"noise_keywords must contain at most 100 entries"}',
    );
    expect(wire.code).toBe('BAD_REQUEST');
    expect(wire.message).toBe('降噪关键词已达上限，请先清理部分关键词');
    expect(wire.message).not.toMatch(/noise_keywords|entries/i);

    const tooLong = parseCoreError(
      'HTTP 400: {"code":"BAD_REQUEST","error":"noise_keyword must be at most 64 characters"}',
    );
    expect(tooLong.message).toBe('降噪关键词最多 64 个字');
    expect(tooLong.message).not.toMatch(/noise_keyword/i);

    const backendChinese = parseCoreError(
      'HTTP 400: {"code":"BAD_REQUEST","error":"降噪关键词已达上限，请先清理部分关键词"}',
    );
    expect(backendChinese.message).toBe('降噪关键词已达上限，请先清理部分关键词');
  });

  it('never exposes undo.operationId, expected_context_digest or internal response fields', () => {
    const digest = parseCoreError(
      'HTTP 400: {"code":"INVALID_CONTEXT_MODE","error":"preview_matched requires expected_context_digest"}',
    );
    expect(digest.code).toBe('INVALID_CONTEXT_MODE');
    expect(digest.message).not.toMatch(/expected_context_digest|preview_matched|_/i);

    const digestRequired = parseCoreError(
      'HTTP 400: {"code":"EXPECTED_CONTEXT_DIGEST_REQUIRED","error":"expected_context_digest is required"}',
    );
    expect(digestRequired.code).toBe('EXPECTED_CONTEXT_DIGEST_REQUIRED');
    expect(digestRequired.message).not.toMatch(/expected_context_digest/i);

    const undo = parseCoreError(new CoreApiError('undo.operationId missing', null, 'PROTOCOL_ERROR'));
    expect(undo.code).toBe('PROTOCOL_ERROR');
    expect(undo.message).toBe('核心服务响应异常，请稍后重试');
    expect(undo.message).not.toMatch(/operationId|undo\./i);

    const camel = sanitizeCoreErrorMessage('expectedContextDigest noiseKeywords keepFeedback', '');
    expect(camel).not.toMatch(/expectedContextDigest|noiseKeywords|keepFeedback/i);

    const wire = parseCoreError(
      'HTTP 500: {"code":"INTERNAL_ERROR","error":"undo.operationId=op; expected_context_digest=abc; noise_keywords=[]"}',
    );
    expect(wire.message).not.toMatch(/operationId|expected_context_digest|noise_keywords|undo\./i);
    expect(wire.message).toBe('关联聊天上下文已失效，请重新打开后重试');
  });
});
