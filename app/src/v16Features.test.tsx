import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { TauriCoreClient } from './api/client';
import { MockCoreClient } from './api/mock';
import { normalizeConfig } from './api/normalize';
import { setActiveProvider } from './api/runtime';
import type { InvokeFn } from './api/types';
import { resetAppStore, useAppStore, type RouteName } from './stores/appStore';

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

function renderRoute(route: RouteName) {
  window.location.hash = `#/${route}`;
  useAppStore.getState().setRoute(route);
  return render(<App />);
}

async function bootMainWith(): Promise<HTMLElement> {
  const { container } = renderRoute('main');
  await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
  return container;
}

async function bootMain(existingClient?: MockCoreClient): Promise<{ client: MockCoreClient; container: HTMLElement }> {
  const client = existingClient ?? installFastMock();
  const container = await bootMainWith();
  return { client, container };
}

async function openSyncSettings(container: HTMLElement): Promise<HTMLElement> {
  fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
  await waitFor(() => expect(screen.getByRole('heading', { name: '微信本地数据库' })).toBeTruthy());
  fireEvent.click(screen.getByRole('tab', { name: '同步与提醒' }));
  await waitFor(() => expect(screen.getByRole('heading', { name: '同步策略' })).toBeTruthy());
  const picker = container.querySelector('.qq-session-picker') as HTMLElement;
  await waitFor(() => expect(picker.querySelectorAll('.qq-session-row').length).toBeGreaterThanOrEqual(6));
  return picker;
}

beforeEach(() => {
  resetAppStore();
  try {
    localStorage.clear();
  } catch {
    // ignore
  }
  window.location.hash = '#/main';
  installFastMock();
});

describe('v1.6 normalizeConfig self_aliases & mention_only_sessions', () => {
  it('parses snake_case and camelCase inputs with trim, dedupe, rune clamp and caps', () => {
    const defaults = normalizeConfig({});
    expect(defaults.selfAliases).toEqual([]);
    expect(defaults.mentionOnlySessions).toEqual([]);

    const parsed = normalizeConfig({
      self_aliases: [' 蒋工 ', '小蒋', '', '蒋工', '  '],
      mention_only_sessions: [' 53620460222@chatroom ', '53620460222@chatroom', '', '999@chatroom'],
    });
    expect(parsed.selfAliases).toEqual(['蒋工', '小蒋']);
    expect(parsed.mentionOnlySessions).toEqual(['53620460222@chatroom', '999@chatroom']);

    const camel = normalizeConfig({
      selfAliases: ' 蒋工, 小蒋，蒋工\n 老蒋 ',
      mentionOnlySessions: ' 53620460222@chatroom\n999@chatroom，53620460222@chatroom ',
    });
    expect(camel.selfAliases).toEqual(['蒋工', '小蒋', '老蒋']);
    expect(camel.mentionOnlySessions).toEqual(['53620460222@chatroom', '999@chatroom']);

    // Each alias clamps to 32 runes (code points, not UTF-16 units).
    const longAlias = '蒋'.repeat(40);
    const clamped = normalizeConfig({
      self_aliases: [longAlias, '😀'.repeat(40), `${'尾'.repeat(31)}🎉`],
    });
    expect(clamped.selfAliases[0]).toBe('蒋'.repeat(32));
    expect(Array.from(clamped.selfAliases[1] ?? '')).toHaveLength(32);
    expect(clamped.selfAliases[1]).toBe('😀'.repeat(32));
    expect(Array.from(clamped.selfAliases[2] ?? '')).toHaveLength(32);
    expect(clamped.selfAliases[2]).toBe(`${'尾'.repeat(31)}🎉`);

    // Dedupe happens after rune clamping so overlong duplicates collapse.
    expect(normalizeConfig({ self_aliases: [longAlias, '蒋'.repeat(32)] }).selfAliases).toEqual(['蒋'.repeat(32)]);

    // Caps: 16 aliases, 200 exact talkers, preserving input order.
    const manyAliases = Array.from({ length: 20 }, (_, index) => `群友${index}`);
    const cappedAliases = normalizeConfig({ self_aliases: manyAliases }).selfAliases;
    expect(cappedAliases).toHaveLength(16);
    expect(cappedAliases[0]).toBe('群友0');
    expect(cappedAliases[15]).toBe('群友15');

    const manySessions = Array.from({ length: 230 }, (_, index) => `${index}@chatroom`);
    const cappedSessions = normalizeConfig({ mention_only_sessions: manySessions }).mentionOnlySessions;
    expect(cappedSessions).toHaveLength(200);
    expect(cappedSessions[0]).toBe('0@chatroom');
    expect(cappedSessions[199]).toBe('199@chatroom');
    expect(cappedSessions).not.toContain('200@chatroom');

    expect(normalizeConfig({ self_aliases: null, mention_only_sessions: null })).toMatchObject({
      selfAliases: [],
      mentionOnlySessions: [],
    });
  });
});

describe('v1.6 config wire serialization, mock persistence & store save', () => {
  it('TauriCoreClient maps camelCase ConfigUpdate fields to snake_case on PUT /v1/config', async () => {
    const calls: Array<{ cmd: string; args?: Record<string, unknown> }> = [];
    const invoke: InvokeFn = async <T,>(cmd: string, args?: Record<string, unknown>) => {
      calls.push({ cmd, args });
      return {
        self_aliases: [' 蒋工 ', '小蒋', '蒋工'],
        mention_only_sessions: [' 53620460222@chatroom ', '998877@chatroom'],
      } as T;
    };
    const client = new TauriCoreClient(invoke);

    const saved = await client.updateConfig({
      model: 'qwen2.5:14b',
      selfAliases: ['蒋工', '小蒋'],
      mentionOnlySessions: ['53620460222@chatroom'],
    });
    expect(calls).toHaveLength(1);
    expect(calls[0]).toEqual({
      cmd: 'core_request',
      args: {
        method: 'PUT',
        path: '/v1/config',
        body: {
          model: 'qwen2.5:14b',
          self_aliases: ['蒋工', '小蒋'],
          mention_only_sessions: ['53620460222@chatroom'],
        },
      },
    });
    const body = calls[0]?.args?.body as Record<string, unknown>;
    expect('selfAliases' in body).toBe(false);
    expect('mentionOnlySessions' in body).toBe(false);
    expect(saved.selfAliases).toEqual(['蒋工', '小蒋']);
    expect(saved.mentionOnlySessions).toEqual(['53620460222@chatroom', '998877@chatroom']);

    // Empty arrays are still transmitted so users can clear both lists.
    calls.length = 0;
    await client.updateConfig({ selfAliases: [], mentionOnlySessions: [] });
    expect(calls[0]?.args?.body).toEqual({ self_aliases: [], mention_only_sessions: [] });

    // Unrelated updates keep the existing body shape unchanged.
    calls.length = 0;
    await client.updateConfig({ attachment_extract_enabled: false });
    expect(calls[0]?.args?.body).toEqual({ attachment_extract_enabled: false });
  });

  it('MockCoreClient defaults, normalizes, persists and clears selfAliases / mentionOnlySessions', async () => {
    const first = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: true, broadcast: false });
    expect(await first.getConfig()).toMatchObject({ selfAliases: [], mentionOnlySessions: [] });

    const saved = await first.updateConfig({
      selfAliases: [' 蒋工 ', '小蒋', '蒋工', '蒋'.repeat(40)],
      mentionOnlySessions: [' 53620460222@chatroom ', '53620460222@chatroom', ''],
    });
    expect(saved.selfAliases).toEqual(['蒋工', '小蒋', '蒋'.repeat(32)]);
    expect(saved.mentionOnlySessions).toEqual(['53620460222@chatroom']);
    first.dispose();

    const second = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: true, broadcast: false });
    expect(await second.getConfig()).toMatchObject({
      selfAliases: ['蒋工', '小蒋', '蒋'.repeat(32)],
      mentionOnlySessions: ['53620460222@chatroom'],
    });
    const raw = localStorage.getItem('wx-todo-studio:mock:v2') ?? '';
    expect(raw).toContain('"selfAliases"');
    expect(raw).toContain('"mentionOnlySessions"');

    const cleared = await second.updateConfig({ selfAliases: [], mentionOnlySessions: [] });
    expect(cleared.selfAliases).toEqual([]);
    expect(cleared.mentionOnlySessions).toEqual([]);
    second.dispose();
  });

  it('appStore.saveConfig preserves both new fields and existing save toast behaviour', async () => {
    installFastMock();
    await act(async () => {
      await useAppStore.getState().bootstrap();
    });
    const saved = await useAppStore.getState().saveConfig({
      selfAliases: ['蒋工', '小蒋'],
      mentionOnlySessions: ['53620460222@chatroom'],
    });
    expect(saved).toMatchObject({
      selfAliases: ['蒋工', '小蒋'],
      mentionOnlySessions: ['53620460222@chatroom'],
    });
    const state = useAppStore.getState();
    expect(state.config).toMatchObject({
      selfAliases: ['蒋工', '小蒋'],
      mentionOnlySessions: ['53620460222@chatroom'],
    });
    expect(state.savingConfig).toBe(false);
    expect(state.toasts.at(-1)).toMatchObject({ kind: 'success', text: '配置已保存' });
  });
});

describe('v1.6 SettingsTab 我的自定义称呼', () => {
  it('edits, dirty-tracks, resets and saves custom self aliases through PUT /v1/config', async () => {
    const client = installFastMock();
    const updateSpy = vi.spyOn(client, 'updateConfig');
    const { container } = await bootMain(client);
    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByRole('heading', { name: '系统设置' })).toBeTruthy());
    fireEvent.click(container.querySelector('[data-settings-tab="ai"]') as HTMLButtonElement);

    expect(screen.getByText('我的自定义称呼')).toBeTruthy();
    expect(screen.queryByText('用于群聊识别未 @ 的点名，优先于微信昵称自动合并；仅本地生效。')).toBeNull();
    const input = screen.getByLabelText('我的自定义称呼') as HTMLInputElement;
    expect(input.value).toBe('');
    expect(input.getAttribute('placeholder')).toBe('例如：蒋工, 小蒋（按回车添加）');
    expect(input.getAttribute('maxlength')).toBe('32');
    expect(screen.queryByText('● 有未保存的修改')).toBeNull();

    // IME composition guards prevent accidental chip commit on Enter.
    fireEvent.change(input, { target: { value: ' 蒋工 ' } });
    fireEvent.compositionStart(input);
    fireEvent.keyDown(input, { key: 'Enter' });
    fireEvent.compositionEnd(input);
    fireEvent.keyDown(input, { key: 'Enter', keyCode: 229 });
    expect(screen.queryByRole('button', { name: '移除称呼：蒋工' })).toBeNull();
    fireEvent.keyDown(input, { key: 'Enter' });
    expect(screen.getByRole('button', { name: '移除称呼：蒋工' })).toBeTruthy();
    expect(input.value).toBe('');

    fireEvent.change(input, { target: { value: '小蒋' } });
    fireEvent.keyDown(input, { key: 'Enter' });
    fireEvent.change(input, { target: { value: '蒋工' } });
    fireEvent.keyDown(input, { key: 'Enter' });
    expect(screen.getAllByRole('button', { name: /移除称呼：/ })).toHaveLength(2);
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();
    expect(screen.getByRole('button', { name: /保存配置/ }).hasAttribute('disabled')).toBe(false);

    // 还原修改 restores the saved config (empty list).
    fireEvent.click(screen.getByRole('button', { name: '还原修改' }));
    await waitFor(() => expect(screen.queryByRole('button', { name: /移除称呼：/ })).toBeNull());
    expect(screen.queryByText('● 有未保存的修改')).toBeNull();

    // Save canonicalizes overlong aliases to 32 runes.
    fireEvent.change(input, { target: { value: '蒋工' } });
    fireEvent.keyDown(input, { key: 'Enter' });
    fireEvent.change(input, { target: { value: '小蒋' } });
    fireEvent.keyDown(input, { key: 'Enter' });
    fireEvent.change(input, { target: { value: '😀'.repeat(40) } });
    fireEvent.keyDown(input, { key: 'Enter' });
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));

    const expectedAliases = ['蒋工', '小蒋', '😀'.repeat(32)];
    await waitFor(() => expect(useAppStore.getState().config?.selfAliases).toEqual(expectedAliases));
    const updateArg = updateSpy.mock.calls.at(-1)?.[0];
    expect(updateArg?.selfAliases).toEqual(expectedAliases);
    expect(updateArg?.mentionOnlySessions).toEqual([]);
    expect(await client.getConfig()).toMatchObject({ selfAliases: expectedAliases });
    await waitFor(() => expect(screen.queryByText('● 有未保存的修改')).toBeNull());
    expect(screen.getAllByRole('button', { name: /移除称呼：/ })).toHaveLength(3);

    // Removing all chips and saving persists an empty array (clearable).
    for (const alias of expectedAliases) {
      fireEvent.click(screen.getByRole('button', { name: `移除称呼：${alias}` }));
    }
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(useAppStore.getState().config?.selfAliases).toEqual([]));
    expect((await client.getConfig()).selfAliases).toEqual([]);
  });
});

describe('v1.6 SettingsTab per-group 仅 @我', () => {
  it('shows 仅 @我 only on group rows, stores exact talkers, enforces ignore exclusion, removes chips and saves', async () => {
    const client = installFastMock();
    const updateSpy = vi.spyOn(client, 'updateConfig');
    const { container } = await bootMain(client);
    const picker = await openSyncSettings(container);
    const row = (name: string): HTMLElement =>
      picker.querySelector(`[data-session-name="${name}"]`) as HTMLElement;
    const mentionChips = (): HTMLElement[] =>
      Array.from(container.querySelectorAll<HTMLElement>('.qq-chip--mention'));

    expect(screen.getByText('仅 @我 群聊 · 0')).toBeTruthy();

    // Group sessions expose the toggle; private chats never render it.
    expect(within(row('项目交付群')).getByRole('button', { name: '仅 @我' }).getAttribute('aria-pressed')).toBe(
      'false',
    );
    expect(within(row('张师兄')).queryByRole('button', { name: '仅 @我' })).toBeNull();
    expect(within(row('陈经理')).queryByRole('button', { name: '仅 @我' })).toBeNull();

    // 关注 and 仅 @我 may coexist; exact talker is stored and chip resolves the group name.
    expect(within(row('项目交付群')).getByRole('button', { name: '已关注' }).getAttribute('aria-pressed')).toBe(
      'true',
    );
    fireEvent.click(within(row('项目交付群')).getByRole('button', { name: '仅 @我' }));
    expect(within(row('项目交付群')).getByRole('button', { name: '仅 @我' }).getAttribute('aria-pressed')).toBe(
      'true',
    );
    expect(within(row('项目交付群')).getByRole('button', { name: '已关注' }).getAttribute('aria-pressed')).toBe(
      'true',
    );
    expect(row('项目交付群').className).toContain('is-mention-only');
    expect(screen.getByText('仅 @我 群聊 · 1')).toBeTruthy();
    expect(mentionChips()).toHaveLength(1);
    expect(mentionChips()[0]?.getAttribute('data-mention-talker')).toBe('234567@chatroom');
    expect(mentionChips()[0]?.querySelector('.qq-chip__name')?.textContent).toBe('项目交付群');
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();

    // 还原修改 drops the unsaved mention-only selection.
    fireEvent.click(screen.getByRole('button', { name: '还原修改' }));
    await waitFor(() =>
      expect(
        within(row('项目交付群')).getByRole('button', { name: '仅 @我' }).getAttribute('aria-pressed'),
      ).toBe('false'),
    );
    expect(mentionChips()).toHaveLength(0);
    expect(screen.getByText('仅 @我 群聊 · 0')).toBeTruthy();
    expect(screen.queryByText('● 有未保存的修改')).toBeNull();

    // 屏蔽 家庭群 → 仅 @我 removes it from ignoreSessions.
    fireEvent.click(within(row('家庭群')).getByRole('button', { name: '屏蔽' }));
    expect(within(row('家庭群')).getByRole('button', { name: '屏蔽' }).getAttribute('aria-pressed')).toBe('true');
    expect(screen.getByRole('button', { name: '取消屏蔽：家庭群' })).toBeTruthy();
    fireEvent.click(within(row('家庭群')).getByRole('button', { name: '仅 @我' }));
    expect(within(row('家庭群')).getByRole('button', { name: '仅 @我' }).getAttribute('aria-pressed')).toBe('true');
    expect(within(row('家庭群')).getByRole('button', { name: '屏蔽' }).getAttribute('aria-pressed')).toBe('false');
    expect(row('家庭群').className).not.toContain('is-ignored');
    expect(screen.queryByRole('button', { name: '取消屏蔽：家庭群' })).toBeNull();
    expect(mentionChips().map((chip) => chip.getAttribute('data-mention-talker'))).toEqual([
      '567890@chatroom',
    ]);

    // 仅 @我 项目交付群 then 屏蔽 项目交付群 removes its talker from mentionOnlySessions.
    fireEvent.click(within(row('项目交付群')).getByRole('button', { name: '仅 @我' }));
    expect(mentionChips().map((chip) => chip.getAttribute('data-mention-talker'))).toEqual([
      '567890@chatroom',
      '234567@chatroom',
    ]);
    fireEvent.click(within(row('项目交付群')).getByRole('button', { name: '屏蔽' }));
    expect(within(row('项目交付群')).getByRole('button', { name: '屏蔽' }).getAttribute('aria-pressed')).toBe(
      'true',
    );
    expect(within(row('项目交付群')).getByRole('button', { name: '仅 @我' }).getAttribute('aria-pressed')).toBe(
      'false',
    );
    expect(within(row('项目交付群')).getByRole('button', { name: '+ 关注' }).getAttribute('aria-pressed')).toBe(
      'false',
    );
    expect(screen.getByRole('button', { name: '取消屏蔽：项目交付群' })).toBeTruthy();
    expect(mentionChips().map((chip) => chip.getAttribute('data-mention-talker'))).toEqual([
      '567890@chatroom',
    ]);

    // One-click × chip removal clears the active mention-only entry.
    fireEvent.click(screen.getByRole('button', { name: '移除仅 @我：家庭群' }));
    expect(mentionChips()).toHaveLength(0);
    expect(within(row('家庭群')).getByRole('button', { name: '仅 @我' }).getAttribute('aria-pressed')).toBe('false');
    expect(screen.getByText('仅 @我 群聊 · 0')).toBeTruthy();

    // Save persists the exact talker list + mutual exclusion result.
    fireEvent.click(within(row('实验室周会群')).getByRole('button', { name: '仅 @我' }));
    expect(screen.getByText('仅 @我 群聊 · 1')).toBeTruthy();
    expect(mentionChips()[0]?.querySelector('.qq-chip__name')?.textContent).toBe('实验室周会群');
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));

    const saved = await waitFor(() => {
      const config = useAppStore.getState().config;
      expect(config?.mentionOnlySessions).toEqual(['345678@chatroom']);
      return config;
    });
    expect(saved?.ignoreSessions).toEqual(['234567@chatroom']);
    expect(saved?.watchSessions).toEqual(['123456@chatroom', '345678@chatroom']);
    const lastUpdate = updateSpy.mock.calls.at(-1)?.[0];
    expect(lastUpdate?.mentionOnlySessions).toEqual(['345678@chatroom']);
    expect(lastUpdate?.ignore_sessions).toEqual(['234567@chatroom']);
    expect(await client.getConfig()).toMatchObject({
      mentionOnlySessions: ['345678@chatroom'],
      ignoreSessions: ['234567@chatroom'],
    });
    await waitFor(() => expect(screen.queryByText('● 有未保存的修改')).toBeNull());
  });

  it('renders preloaded mention-only sessions with resolved names, talker fallback and chip removal', async () => {
    const client = installFastMock();
    await client.updateConfig({
      mentionOnlySessions: ['234567@chatroom', '99887766@chatroom'],
    });
    const container = await bootMainWith();
    const picker = await openSyncSettings(container);
    const chips = Array.from(container.querySelectorAll<HTMLElement>('.qq-chip--mention'));
    expect(chips.map((chip) => chip.querySelector('.qq-chip__name')?.textContent)).toEqual([
      '项目交付群',
      '99887766@chatroom',
    ]);
    expect(screen.getByText('仅 @我 群聊 · 2')).toBeTruthy();
    const groupRow = picker.querySelector('[data-session-name="项目交付群"]') as HTMLElement;
    expect(within(groupRow).getByRole('button', { name: '仅 @我' }).getAttribute('aria-pressed')).toBe('true');

    // Fallback talker chip can be removed with one click.
    fireEvent.click(screen.getByRole('button', { name: '移除仅 @我：99887766@chatroom' }));
    expect(container.querySelectorAll('.qq-chip--mention')).toHaveLength(1);
    expect(screen.getByText('仅 @我 群聊 · 1')).toBeTruthy();
  });
});
