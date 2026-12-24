import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { App } from './App';
import { CoreApiError, TauriCoreClient } from './api/client';
import { MockCoreClient } from './api/mock';
import {
  buildImageDataUrl,
  normalizeConfig,
  normalizeTaskContext,
  normalizeWechatImage,
  normalizeWechatImageKeyResult,
  normalizeWechatStatus,
} from './api/normalize';
import { setActiveProvider } from './api/runtime';
import type { InvokeFn, WechatImage } from './api/types';
import {
  TaskContextModal,
  WECHAT_IMAGE_CACHE_MAX_BYTES,
  WECHAT_IMAGE_CACHE_MAX_ENTRIES,
  clearWechatImageCache,
  getWechatImageCacheStats,
  loadWechatImage,
} from './components/context/TaskContextModal';
import { resetAppStore, useAppStore, type RouteName } from './stores/appStore';

const SAMPLE_IMAGE_ID = 'a1b2c3d4e5f60718293a4b5c6d7e8f90';

function installFastMock(): MockCoreClient {
  const client = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: false, broadcast: false });
  setActiveProvider({
    mode: 'mock',
    client,
    subscribe: (onEvent) => client.subscribe(onEvent),
    dispose: () => client.dispose(),
  });
  return client;
}

function setHash(route: RouteName): void {
  window.location.hash = `#/${route}`;
}

function renderRoute(route: RouteName) {
  setHash(route);
  useAppStore.getState().setRoute(route);
  return render(<App />);
}

beforeEach(() => {
  resetAppStore();
  clearWechatImageCache();
  try {
    localStorage.clear();
  } catch {
    // ignore
  }
  window.location.hash = '#/main';
  installFastMock();
});

describe('v1.3 normalize helpers & safe MIME allowlist', () => {
  it('maps v1.3 context message image fields and preserves available=false', () => {
    const ctx = normalizeTaskContext({
      task_id: 'tsk_1',
      talker: '123456@chatroom',
      talker_name: '研究生通知群',
      messages: [
        {
          seq: 1,
          time: 1798020000,
          sender: 'wxid_a',
          sender_name: '李同学',
          content: '[图片]',
          is_anchor: false,
          msg_type: 3,
          image_id: SAMPLE_IMAGE_ID,
          image_available: true,
        },
        {
          seq: 2,
          sender: 'wxid_b',
          sender_name: '王同学',
          content: '[图片]',
          msgType: 3,
          imageId: SAMPLE_IMAGE_ID,
          imageAvailable: false,
        },
        {
          seq: 3,
          sender: 'self',
          sender_name: '我',
          content: '普通文本消息',
        },
      ],
    });

    expect(ctx.messages).toHaveLength(3);
    expect(ctx.messages[0]).toMatchObject({
      seq: 1,
      msgType: 3,
      imageId: SAMPLE_IMAGE_ID,
      imageAvailable: true,
      content: '[图片]',
    });
    expect(ctx.messages[1]).toMatchObject({
      msgType: 3,
      imageId: SAMPLE_IMAGE_ID,
      imageAvailable: false,
    });
    // Legacy text messages stay untouched (no image fields are fabricated).
    expect(ctx.messages[2]).not.toHaveProperty('msgType');
    expect(ctx.messages[2]).not.toHaveProperty('imageId');
    expect(ctx.messages[2]).not.toHaveProperty('imageAvailable');
  });

  it('normalizes v1.3 vision config with safe defaults and 1..20 clamping', () => {
    const defaults = normalizeConfig({});
    expect(defaults.visionEnabled).toBe(false);
    expect(defaults.visionModel).toBe('');
    expect(defaults.visionMaxImagesPerSync).toBe(6);

    expect(
      normalizeConfig({
        vision_enabled: 1,
        vision_model: ' qwen2.5vl:7b ',
        vision_max_images_per_sync: 12,
      }),
    ).toMatchObject({
      visionEnabled: true,
      visionModel: 'qwen2.5vl:7b',
      visionMaxImagesPerSync: 12,
    });

    expect(
      normalizeConfig({
        visionEnabled: true,
        visionModel: 'gpt-4o-mini',
        visionMaxImagesPerSync: 99,
      }),
    ).toMatchObject({ visionEnabled: true, visionModel: 'gpt-4o-mini', visionMaxImagesPerSync: 20 });
    expect(normalizeConfig({ vision_max_images_per_sync: 0 }).visionMaxImagesPerSync).toBe(1);
    expect(normalizeConfig({ vision_max_images_per_sync: -5 }).visionMaxImagesPerSync).toBe(1);
    expect(normalizeConfig({ vision_max_images_per_sync: 'not-a-number' }).visionMaxImagesPerSync).toBe(6);
  });

  it('normalizes v1.3 WechatStatus image-key and attachment-dir fields', () => {
    const status = normalizeWechatStatus({
      wechat_ready: true,
      keys_count: 6,
      decrypted_dbs: 4,
      image_key_set: true,
      image_key_masked: '012****cdef',
      attach_dir_present: true,
    });
    expect(status).toMatchObject({
      imageKeySet: true,
      imageKeyMasked: '012****cdef',
      attachDirPresent: true,
    });

    const defaults = normalizeWechatStatus({});
    expect(defaults).toMatchObject({
      imageKeySet: false,
      imageKeyMasked: null,
      attachDirPresent: false,
    });

    const camel = normalizeWechatStatus({
      imageKeySet: true,
      imageKeyMasked: '',
      attachDirPresent: false,
    });
    expect(camel.imageKeySet).toBe(true);
    expect(camel.imageKeyMasked).toBeNull();
    expect(camel.attachDirPresent).toBe(false);
  });

  it('only builds data URLs for allowlisted raster image MIME types and valid base64', () => {
    for (const mime of ['image/jpeg', 'image/png', 'image/webp', 'image/gif', 'image/bmp']) {
      expect(buildImageDataUrl(mime, 'AAAA')).toBe(`data:${mime};base64,AAAA`);
    }
    expect(buildImageDataUrl('IMAGE/PNG', 'AAAA')).toBe('data:image/png;base64,AAAA');
    expect(buildImageDataUrl('image/png', '')).toBeNull();
    expect(buildImageDataUrl('image/png', '   ')).toBeNull();
    expect(buildImageDataUrl('image/png', 'not valid base64 !!!')).toBeNull();
    for (const mime of [
      'image/svg+xml',
      'image/svg',
      'text/html',
      'application/javascript',
      'image/x-icon',
      'https://evil.example/a.png',
      '',
    ]) {
      expect(buildImageDataUrl(mime, 'AAAA')).toBeNull();
    }

    const safe = normalizeWechatImage({
      ok: true,
      id: SAMPLE_IMAGE_ID,
      format: 'png',
      mime: 'image/png',
      size: 687,
      encryption: 'v2',
      data_base64: 'AAAA',
    });
    expect(safe.dataUrl).toBe('data:image/png;base64,AAAA');
    expect(safe).toMatchObject({
      id: SAMPLE_IMAGE_ID,
      format: 'png',
      mime: 'image/png',
      size: 687,
      encryption: 'v2',
      dataBase64: 'AAAA',
    });

    const rejected = normalizeWechatImage({
      ok: true,
      id: SAMPLE_IMAGE_ID,
      mime: 'image/svg+xml',
      data_base64: 'PHN2ZyBvbmxvYWQ9YWxlcnQoMSk+',
    });
    expect(rejected.dataUrl).toBeNull();
    expect(rejected.mime).toBe('image/svg+xml');
  });

  it('normalizes the image-key result without exposing raw keys', () => {
    const result = normalizeWechatImageKeyResult({
      ok: true,
      wxid: 'wxid_dm****mock',
      verified: true,
      sample_count: 2,
      image_key_masked: '012****cdef',
      aes_key: 'raw-secret-must-not-appear',
    });
    expect(result).toEqual({
      ok: true,
      wxid: 'wxid_dm****mock',
      verified: true,
      sampleCount: 2,
      imageKeyMasked: '012****cdef',
    });
    expect(JSON.stringify(result)).not.toContain('raw-secret-must-not-appear');
  });

  it('TauriCoreClient speaks the frozen v1.3 image-key and image wire contract', async () => {
    const calls: Array<{ cmd: string; args?: Record<string, unknown> }> = [];
    const invoke: InvokeFn = async <T,>(cmd: string, args?: Record<string, unknown>) => {
      calls.push({ cmd, args });
      const path = String(args?.path ?? '');
      if (path === '/v1/wechat/image-key') {
        return {
          ok: true,
          wxid: 'wxid_dm****mock',
          verified: true,
          sample_count: 2,
          image_key_masked: '012****cdef',
        } as T;
      }
      if (path.startsWith('/v1/wechat/images/')) {
        return {
          ok: true,
          id: SAMPLE_IMAGE_ID,
          format: 'png',
          mime: 'image/png',
          size: 687,
          encryption: 'v2',
          data_base64: 'AAAA',
        } as T;
      }
      return {} as T;
    };
    const client = new TauriCoreClient(invoke);

    const keyResult = await client.setWechatImageKey('0123456789abcdef0123456789abcdef');
    expect(keyResult).toMatchObject({ ok: true, verified: true, sampleCount: 2, imageKeyMasked: '012****cdef' });
    expect(calls[0]).toEqual({
      cmd: 'core_request',
      args: { method: 'POST', path: '/v1/wechat/image-key', body: { aes_key: '0123456789abcdef0123456789abcdef' } },
    });

    const image = await client.getWechatImage(SAMPLE_IMAGE_ID, { talker: '123456@chatroom', ts: 1798020000 });
    expect(calls[1]).toEqual({
      cmd: 'core_request',
      args: {
        method: 'GET',
        path: `/v1/wechat/images/${SAMPLE_IMAGE_ID}?talker=123456%40chatroom&ts=1798020000`,
        body: null,
      },
    });
    expect(image.dataUrl).toBe('data:image/png;base64,AAAA');
  });

  it('MockCoreClient implements v1.3 image preview, masked image key and vision config', async () => {
    const client = installFastMock();

    const context = await client.getTaskContext('tsk_mock_002');
    const imageMessage = context.messages.find((message) => message.msgType === 3);
    expect(imageMessage).toMatchObject({
      msgType: 3,
      imageId: SAMPLE_IMAGE_ID,
      imageAvailable: true,
    });

    const image = await client.getWechatImage(SAMPLE_IMAGE_ID);
    expect(image.mime).toBe('image/png');
    expect(image.dataUrl).toMatch(/^data:image\/png;base64,[A-Za-z0-9+/=]+$/);
    expect(image.size).toBeGreaterThan(0);
    expect(image.encryption).toBe('v2');

    const rawKey = '0123456789abcdef0123456789abcdef';
    const keyResult = await client.setWechatImageKey(rawKey);
    expect(keyResult).toMatchObject({ ok: true, verified: true, sampleCount: 2 });
    expect(keyResult.imageKeyMasked).not.toBe(rawKey);
    expect(keyResult.imageKeyMasked).toContain('****');
    const status = await client.wechatStatus();
    expect(status.imageKeySet).toBe(true);
    expect(status.imageKeyMasked).toBe(keyResult.imageKeyMasked);
    expect(status.attachDirPresent).toBe(true);
    expect(JSON.stringify(status)).not.toContain(rawKey);
    expect(JSON.stringify(await client.getConfig())).not.toContain(rawKey);

    const defaults = await client.getConfig();
    expect(defaults).toMatchObject({ visionEnabled: false, visionModel: '', visionMaxImagesPerSync: 6 });
    const saved = await client.updateConfig({
      vision_enabled: true,
      vision_model: ' qwen2.5vl:7b ',
      vision_max_images_per_sync: 99,
    });
    expect(saved).toMatchObject({ visionEnabled: true, visionModel: 'qwen2.5vl:7b', visionMaxImagesPerSync: 20 });
    expect(await client.getConfig()).toMatchObject({
      visionEnabled: true,
      visionModel: 'qwen2.5vl:7b',
      visionMaxImagesPerSync: 20,
    });
  });
});

describe('v1.3 TaskContextModal inline image preview & lightbox', () => {
  it('loads once, caches the thumbnail, opens the lightbox and closes it before the transcript modal', async () => {
    const client = installFastMock();
    const sample = await client.getWechatImage(SAMPLE_IMAGE_ID);
    let resolveImage: (image: WechatImage) => void = () => undefined;
    let imageCalls = 0;
    client.getWechatImage = async () => {
      imageCalls += 1;
      return new Promise<WechatImage>((resolve) => {
        resolveImage = resolve;
      });
    };

    await act(async () => {
      await useAppStore.getState().bootstrap();
    });
    render(<TaskContextModal />);
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_002')!;
    act(() => {
      useAppStore.getState().openTaskContext(task);
    });
    const dialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    await waitFor(() =>
      expect(dialog.querySelector('.qq-chat-image-state')?.textContent).toContain('正在解密图片…'),
    );

    await act(async () => {
      resolveImage(sample);
    });
    const thumbnail = await waitFor(() => dialog.querySelector('img.qq-chat-image-thumb') as HTMLImageElement);
    expect(thumbnail.getAttribute('src')).toBe(sample.dataUrl);
    expect(thumbnail.getAttribute('alt')).toBe('微信聊天原图');
    expect(imageCalls).toBe(1);

    // Read-only: no inputs/forms and no send/reply/forward controls.
    expect(dialog.querySelectorAll('input, textarea, select, form')).toHaveLength(0);
    const buttons = within(dialog).getAllByRole('button');
    expect(buttons.some((button) => /发送|回复|转发|提交/.test(button.textContent ?? ''))).toBe(false);
    expect(within(dialog).getByText('查看原图')).toBeTruthy();

    // Clicking the thumbnail opens the Retro lightbox with encryption badge + size.
    fireEvent.click(within(dialog).getByRole('button', { name: '查看原图' }));
    const lightbox = await screen.findByRole('dialog', { name: '原图预览' });
    expect(lightbox.textContent).toContain('V2 解密');
    expect(lightbox.textContent).toContain('KB');
    expect(lightbox.querySelector('img')?.getAttribute('src')).toBe(sample.dataUrl);

    // Escape closes the lightbox first; the transcript modal stays open.
    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '原图预览' })).toBeNull());
    expect(screen.getByRole('dialog', { name: '查看微信原话' })).toBeTruthy();

    // Backdrop click also closes only the lightbox.
    fireEvent.click(within(dialog).getByRole('button', { name: '查看原图' }));
    const reopened = await screen.findByRole('dialog', { name: '原图预览' });
    fireEvent.mouseDown(reopened);
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '原图预览' })).toBeNull());
    expect(screen.getByRole('dialog', { name: '查看微信原话' })).toBeTruthy();

    // Close and reopen: the session cache serves the image without a second request.
    fireEvent.click(within(dialog).getByRole('button', { name: '关闭' }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '查看微信原话' })).toBeNull());
    act(() => {
      useAppStore.getState().openTaskContext(task);
    });
    const reopenedDialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    await waitFor(() => expect(reopenedDialog.querySelector('img.qq-chat-image-thumb')).toBeTruthy());
    expect(imageCalls).toBe(1);

    // Plain Escape now closes the transcript modal.
    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '查看微信原话' })).toBeNull());
  });

  it('shows a 422 missing-image-key hint with retry, then loads once the key is saved', async () => {
    const client = installFastMock();
    const original = client.getWechatImage.bind(client);
    let fail = true;
    client.getWechatImage = async (id, params) => {
      if (fail) throw new CoreApiError('需要配置微信 V2 图片密钥', 422, 'IMAGE_KEY_REQUIRED');
      return original(id, params);
    };

    await act(async () => {
      await useAppStore.getState().bootstrap();
    });
    render(<TaskContextModal />);
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_002')!;
    act(() => {
      useAppStore.getState().openTaskContext(task);
    });
    const dialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    await waitFor(() =>
      expect(dialog.textContent).toContain(
        '需要配置微信 V2 图片密钥（前往「微信数据」点击「自动识别」）',
      ),
    );
    expect(dialog.querySelector('img.qq-chat-image-thumb')).toBeNull();

    fail = false;
    fireEvent.click(within(dialog).getByRole('button', { name: '重试' }));
    await waitFor(() => expect(dialog.querySelector('img.qq-chat-image-thumb')).toBeTruthy());
    expect(dialog.textContent).not.toContain('需要配置微信 V2 图片密钥');
  });

  it('maps 415 wxgf, 404 missing cache and 413 size errors to accurate hints', async () => {
    const cases: Array<{ status: number; message: string; expected: string }> = [
      {
        status: 415,
        message: 'unsupported image format (wxgf)',
        expected: '该图片为微信专有 wxgf 格式且本机无 JPEG 缩略图，暂不支持预览',
      },
      {
        status: 404,
        message: 'image not found',
        expected: '本机未找到该图片缓存文件（可能尚未在微信中查看加载）',
      },
      {
        status: 413,
        message: 'image too large',
        expected: '图片体积超过本地预览上限',
      },
    ];
    for (const tc of cases) {
      clearWechatImageCache();
      const client = installFastMock();
      client.getWechatImage = async () => {
        throw new CoreApiError(tc.message, tc.status, 'CORE_ERROR');
      };
      await act(async () => {
        await useAppStore.getState().bootstrap();
      });
      const view = render(<TaskContextModal />);
      const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_002')!;
      act(() => {
        useAppStore.getState().openTaskContext(task);
      });
      const dialog = await screen.findByRole('dialog', { name: '查看微信原话' });
      await waitFor(() => expect(dialog.textContent).toContain(tc.expected));
      expect(dialog.querySelector('img.qq-chat-image-thumb')).toBeNull();
      expect(dialog.querySelector('.qq-chat-image-thumb-btn')).toBeNull();
      view.unmount();
      act(() => {
        useAppStore.getState().closeTaskContext();
      });
    }
  });

  it('defensively hides raw WeChat image XML on msgType=3 messages', async () => {
    const client = installFastMock();
    const originalContext = client.getTaskContext.bind(client);
    client.getTaskContext = async (id, options) => {
      const context = await originalContext(id, options);
      return {
        ...context,
        messages: [
          {
            seq: 1,
            time: 1798020000,
            timeIso: '2026-12-23T10:00:00.000Z',
            sender: 'wxid_member',
            senderName: '李同学',
            isSelf: false,
            content:
              '<?xml version="1.0"?>\n<msg>\n\t<img aeskey="secret123" md5="a1b2c3d4e5f60718293a4b5c6d7e8f90" /></msg>',
            isAnchor: false,
            msgType: 3,
            imageId: SAMPLE_IMAGE_ID,
            imageAvailable: false,
          },
          {
            seq: 2,
            time: 1798020010,
            timeIso: '2026-12-23T10:00:10.000Z',
            sender: 'wxid_member',
            senderName: '李同学',
            isSelf: false,
            content: '<msg><img aeskey="secondsecret" /></msg>',
            isAnchor: false,
            msgType: 3,
            imageAvailable: false,
          },
          {
            seq: 3,
            time: 1798020020,
            timeIso: '2026-12-23T10:00:20.000Z',
            sender: 'wxid_member',
            senderName: '李同学',
            isSelf: false,
            content: '<img aeskey="thirdsecret" />',
            isAnchor: false,
            msgType: 3,
            imageAvailable: false,
          },
        ],
      };
    };

    await act(async () => {
      await useAppStore.getState().bootstrap();
    });
    render(<TaskContextModal />);
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_002')!;
    act(() => {
      useAppStore.getState().openTaskContext(task);
    });
    const dialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    await waitFor(() => expect(dialog.querySelectorAll('.qq-chat-msg')).toHaveLength(3));
    expect(dialog.querySelector('.qq-chat-msg__content')).toBeNull();
    expect(dialog.textContent).not.toContain('<?xml');
    expect(dialog.textContent).not.toContain('<msg');
    expect(dialog.textContent).not.toContain('aeskey');
    expect(dialog.textContent).not.toContain('secret123');
    expect(dialog.textContent).not.toContain('secondsecret');
    expect(dialog.textContent).not.toContain('thirdsecret');
  });

  it('renders the unavailable pill for uncached images without requesting them', async () => {
    const client = installFastMock();
    const originalContext = client.getTaskContext.bind(client);
    let imageCalls = 0;
    const originalImage = client.getWechatImage.bind(client);
    client.getWechatImage = async (id, params) => {
      imageCalls += 1;
      return originalImage(id, params);
    };
    client.getTaskContext = async (id, options) => {
      const context = await originalContext(id, options);
      return {
        ...context,
        messages: [
          {
            seq: 1,
            time: 1798020000,
            timeIso: '2026-12-23T10:00:00.000Z',
            sender: 'wxid_member',
            senderName: '李同学',
            isSelf: false,
            content: '[图片]',
            isAnchor: false,
            msgType: 3,
            imageId: SAMPLE_IMAGE_ID,
            imageAvailable: false,
          },
        ],
      };
    };

    await act(async () => {
      await useAppStore.getState().bootstrap();
    });
    render(<TaskContextModal />);
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_002')!;
    act(() => {
      useAppStore.getState().openTaskContext(task);
    });
    const dialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    await waitFor(() =>
      expect(dialog.querySelector('.qq-chat-image-pill')?.textContent).toBe(
        '[图片 · 本机未缓存或需配置 V2 图片密钥]',
      ),
    );
    expect(imageCalls).toBe(0);
    expect(dialog.querySelector('.qq-chat-image-thumb-btn')).toBeNull();
  });

  it('rejects non-image MIME payloads instead of rendering them', async () => {
    const client = installFastMock();
    client.getWechatImage = async () => ({
      ok: true,
      id: SAMPLE_IMAGE_ID,
      format: 'svg',
      mime: 'image/svg+xml',
      size: 24,
      encryption: 'v2',
      dataBase64: 'PHN2Zz48L3N2Zz4=',
      dataUrl: null,
    });

    await act(async () => {
      await useAppStore.getState().bootstrap();
    });
    render(<TaskContextModal />);
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_002')!;
    act(() => {
      useAppStore.getState().openTaskContext(task);
    });
    const dialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    await waitFor(() => expect(dialog.textContent).toContain('图片数据校验失败'));
    expect(dialog.querySelector('img')).toBeNull();
    expect(dialog.querySelector('.qq-chat-image-thumb-btn')).toBeNull();
  });
});

describe('v1.3 TaskContextModal bounded image LRU cache', () => {
  it('evicts the oldest entry past 24 entries, moves hits to MRU and drops raw base64', async () => {
    const client = installFastMock();
    let calls = 0;
    client.getWechatImage = async (id) => {
      calls += 1;
      return {
        ok: true,
        id,
        format: 'png',
        mime: 'image/png',
        size: 3,
        encryption: 'v2',
        dataBase64: 'AAAA',
        dataUrl: 'data:image/png;base64,AAAA',
      };
    };
    const ids = Array.from({ length: 26 }, (_, index) => index.toString(16).padStart(32, '0'));

    for (const id of ids.slice(0, 25)) {
      const entry = await loadWechatImage(client, id, {});
      expect(entry).not.toBeNull();
      // Cache entries keep only dataUrl + metadata, never the raw base64 copy.
      expect(Object.keys(entry!).sort()).toEqual(
        ['dataUrl', 'encryption', 'format', 'id', 'mime', 'ok', 'size'].sort(),
      );
      expect('dataBase64' in (entry as unknown as Record<string, unknown>)).toBe(false);
    }
    expect(calls).toBe(25);
    expect(WECHAT_IMAGE_CACHE_MAX_ENTRIES).toBe(24);
    expect(WECHAT_IMAGE_CACHE_MAX_BYTES).toBe(24 * 1024 * 1024);

    const stats = getWechatImageCacheStats(client);
    expect(stats.entries).toBe(24);
    expect(stats.bytes).toBe(24 * 'data:image/png;base64,AAAA'.length);
    // Oldest entry (ids[0]) was evicted; ids[1] is now the oldest.
    expect(stats.ids).toEqual(ids.slice(1, 25));

    // A cache hit moves the entry to the tail without issuing a new request.
    const hit = await loadWechatImage(client, ids[1]!, {});
    expect(hit?.id).toBe(ids[1]);
    expect(calls).toBe(25);
    expect(getWechatImageCacheStats(client).ids.at(-1)).toBe(ids[1]);

    // Inserting ids[25] now evicts the next oldest (ids[2]), not the touched ids[1].
    await loadWechatImage(client, ids[25]!, {});
    const after = getWechatImageCacheStats(client);
    expect(after.entries).toBe(24);
    expect(after.ids).not.toContain(ids[2]);
    expect(after.ids).toContain(ids[1]);
    expect(after.ids.at(-1)).toBe(ids[25]);
  });

  it('evicts entries that push total cache bytes above 24 MiB', async () => {
    const client = installFastMock();
    const payload = 'A'.repeat(WECHAT_IMAGE_CACHE_MAX_BYTES);
    let calls = 0;
    client.getWechatImage = async (id) => {
      calls += 1;
      return {
        ok: true,
        id,
        format: 'png',
        mime: 'image/png',
        size: payload.length,
        encryption: 'v2',
        dataBase64: payload,
        dataUrl: `data:image/png;base64,${payload}`,
      };
    };

    const oversized = 'f'.repeat(32);
    await loadWechatImage(client, oversized, {});
    expect(calls).toBe(1);
    const empty = getWechatImageCacheStats(client);
    expect(empty.entries).toBe(0);
    expect(empty.bytes).toBe(0);

    // A small image still caches normally after the oversized entry was evicted.
    client.getWechatImage = async (id) => ({
      ok: true,
      id,
      format: 'png',
      mime: 'image/png',
      size: 3,
      encryption: 'v2',
      dataBase64: 'AAAA',
      dataUrl: 'data:image/png;base64,AAAA',
    });
    const small = '1'.repeat(32);
    await loadWechatImage(client, small, {});
    const smallStats = getWechatImageCacheStats(client);
    expect(smallStats.ids).toEqual([small]);
    expect(smallStats.bytes).toBe('data:image/png;base64,AAAA'.length);
  });
});

describe('v1.3 SettingsTab image key & vision controls', () => {
  it('keeps the V2 image key panel collapsed by default and saves a masked password input', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByRole('heading', { name: '微信本地数据库' })).toBeTruthy());

    const details = Array.from(container.querySelectorAll('details.qq-key-details')).find((item) =>
      item.textContent?.includes('V2 图片密钥'),
    ) as HTMLDetailsElement | undefined;
    expect(details).toBeTruthy();
    expect(details!.open).toBe(false);
    const summary = details!.querySelector('summary') as HTMLElement;
    expect(summary.textContent).toContain('V2 图片密钥');
    const statusPill = details!.querySelector('.qq-image-key-status') as HTMLElement;
    expect(statusPill.textContent).toBe('未配置');

    details!.open = true;
    const input = details!.querySelector('#wx-image-key') as HTMLInputElement;
    expect(input.type).toBe('password');
    expect(input.getAttribute('autocomplete')).toBe('off');
    expect(input.getAttribute('spellcheck')).toBe('false');

    const rawKey = '0123456789abcdef0123456789abcdef';
    fireEvent.change(input, { target: { value: rawKey } });
    fireEvent.click(within(details!).getByRole('button', { name: '校验并保存图片密钥' }));

    await waitFor(() => expect(useAppStore.getState().wechat?.imageKeySet).toBe(true));
    const masked = useAppStore.getState().wechat?.imageKeyMasked ?? '';
    expect(masked).not.toBe(rawKey);
    expect(masked).toContain('****');
    expect(statusPill.textContent).toBe(`已存钥匙串 · ${masked}`);
    expect(input.value).toBe('');
    expect(JSON.stringify(useAppStore.getState())).not.toContain(rawKey);
    expect(JSON.stringify(localStorage)).not.toContain(rawKey);
    expect(useAppStore.getState().toasts.every((toast) => !toast.text.includes(rawKey))).toBe(true);
    expect(useAppStore.getState().toasts.some((toast) => toast.text.includes('图片密钥校验通过'))).toBe(true);

    const persisted = await client.wechatStatus();
    expect(persisted.imageKeySet).toBe(true);
    expect(persisted.imageKeyMasked).toBe(masked);
    expect(JSON.stringify(persisted)).not.toContain(rawKey);

    // Clear button resets unsaved input.
    fireEvent.change(input, { target: { value: 'draft-image-key' } });
    fireEvent.click(within(details!).getByRole('button', { name: '清空' }));
    expect(input.value).toBe('');

    // Auto-derive button invokes POST /v1/wechat/image-key/auto without sudo or raw key leakage.
    const autoBtn = within(details!).getByRole('button', { name: '自动识别' });
    fireEvent.click(autoBtn);
    await waitFor(() =>
      expect(useAppStore.getState().toasts.some((toast) => toast.text.includes('已离线自动识别并保存 V2 图片密钥'))).toBe(true),
    );
    expect(useAppStore.getState().wechat?.imageKeySet).toBe(true);
    expect(useAppStore.getState().wechat?.imageKeyMasked).toContain('****');
  });

  it('merges media toggles and wires opt-in visionEnabled/visionModel/visionMaxImagesPerSync through dirty, save, reset and clamping', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByRole('heading', { name: '系统设置' })).toBeTruthy());
    fireEvent.click(container.querySelector('[data-settings-tab="ai"]') as HTMLButtonElement);

    expect(screen.queryByText('多模态识图提待办')).toBeNull();
    expect(screen.queryByText('启用识图提取')).toBeNull();
    expect(screen.queryByText('附件正文抽取')).toBeNull();
    expect(screen.getByText('媒体内容识别')).toBeTruthy();
    const attachmentSwitch = screen.getByRole('switch', { name: '解析文档附件' });
    expect(attachmentSwitch.getAttribute('aria-checked')).toBe('true');
    const visionSwitch = screen.getByRole('switch', { name: '识别聊天图片' });
    expect(visionSwitch.getAttribute('aria-checked')).toBe('false');
    expect(screen.queryByLabelText('独立识图模型')).toBeNull();
    expect(screen.queryByLabelText('单次同步最多识图数')).toBeNull();
    expect(screen.queryByText('● 有未保存的修改')).toBeNull();

    fireEvent.click(visionSwitch);
    expect(visionSwitch.getAttribute('aria-checked')).toBe('true');
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();

    const modelInput = screen.getByLabelText('独立识图模型') as HTMLInputElement;
    const maxInput = screen.getByLabelText('单次同步最多识图数') as HTMLInputElement;
    expect(modelInput.value).toBe('');
    expect(modelInput.getAttribute('placeholder')).toBe('留空复用主模型');
    expect(modelInput.getAttribute('maxlength')).toBe('128');
    expect(modelInput.getAttribute('autocomplete')).toBe('off');
    expect(modelInput.getAttribute('spellcheck')).toBe('false');
    expect(maxInput.value).toBe('6');
    expect(maxInput.getAttribute('type')).toBe('number');
    expect(maxInput.getAttribute('min')).toBe('1');
    expect(maxInput.getAttribute('max')).toBe('20');

    // IME composition guards Enter while keeping the field editable.
    const composingEnter = new KeyboardEvent('keydown', {
      key: 'Enter',
      isComposing: true,
      bubbles: true,
      cancelable: true,
    });
    modelInput.dispatchEvent(composingEnter);
    expect(composingEnter.defaultPrevented).toBe(true);
    fireEvent.compositionStart(modelInput);
    const guardedEnter = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true });
    modelInput.dispatchEvent(guardedEnter);
    expect(guardedEnter.defaultPrevented).toBe(true);
    fireEvent.compositionEnd(modelInput);

    fireEvent.change(modelInput, { target: { value: ' qwen2.5vl:7b ' } });
    fireEvent.change(maxInput, { target: { value: '12' } });
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));

    await waitFor(() => expect(useAppStore.getState().config?.visionEnabled).toBe(true));
    expect(useAppStore.getState().config).toMatchObject({
      visionEnabled: true,
      visionModel: 'qwen2.5vl:7b',
      visionMaxImagesPerSync: 12,
    });
    const persisted = await client.getConfig();
    expect(persisted).toMatchObject({
      visionEnabled: true,
      visionModel: 'qwen2.5vl:7b',
      visionMaxImagesPerSync: 12,
    });
    // Vision settings live only in saved core config, never in localStorage.
    const stored = Array.from({ length: localStorage.length }, (_, index) => {
      const key = localStorage.key(index) ?? '';
      return `${key}=${localStorage.getItem(key) ?? ''}`;
    }).join('\n');
    expect(stored).not.toContain('qwen2.5vl:7b');
    expect(stored).not.toContain('visionEnabled');
    await waitFor(() => expect(screen.queryByText('● 有未保存的修改')).toBeNull());

    // Reset restores the saved vision fields.
    fireEvent.change(screen.getByLabelText('独立识图模型'), {
      target: { value: 'other-vision-model' },
    });
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: '还原修改' }));
    await waitFor(() =>
      expect((screen.getByLabelText('独立识图模型') as HTMLInputElement).value).toBe(
        'qwen2.5vl:7b',
      ),
    );
    expect(screen.queryByText('● 有未保存的修改')).toBeNull();

    // Out-of-range counts clamp to 1..20 on save.
    fireEvent.change(screen.getByLabelText('单次同步最多识图数'), { target: { value: '99' } });
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(useAppStore.getState().config?.visionMaxImagesPerSync).toBe(20));
    await waitFor(() =>
      expect((screen.getByLabelText('单次同步最多识图数') as HTMLInputElement).value).toBe('20'),
    );

    // Turning the opt-in off persists false and hides the dependent fields.
    fireEvent.click(screen.getByRole('switch', { name: '识别聊天图片' }));
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(useAppStore.getState().config?.visionEnabled).toBe(false));
    await waitFor(() => expect(screen.queryByLabelText('独立识图模型')).toBeNull());
    expect(screen.queryByLabelText('单次同步最多识图数')).toBeNull();
    expect((await client.getConfig()).visionEnabled).toBe(false);
  });
});
