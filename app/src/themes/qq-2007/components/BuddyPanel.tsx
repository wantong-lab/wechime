import type { BuddyPanelProps, BuddyQuickAction } from '../../types';
import { useValueBump } from '../../../motion';
import { formatPercent } from '../../../utils/format';
import { EmblemIcon, Glyph, Mascot, type GlyphName } from '../icons';

const BACKEND_LABEL: Record<string, string> = {
  ollama: 'Ollama',
  deepseek: 'DeepSeek',
  openai_compatible: 'OpenAI 兼容',
};

const QUICK_ACTIONS: Array<{ id: BuddyQuickAction; label: string; icon: GlyphName }> = [
  { id: 'tasks', label: '待办', icon: 'tasks' },
  { id: 'high', label: '高优', icon: 'star' },
  { id: 'sync', label: '同步', icon: 'sync' },
  { id: 'settings', label: '设置', icon: 'settings' },
];

/** Right-hand QQ 2007 companion panel: 「待办小蓝」 mascot + live status radar. */
export function QQ2007BuddyPanel(props: BuddyPanelProps) {
  return <RetroBuddyPanel {...props} />;
}

export const RetroBuddyPanel = function RetroBuddyPanel({
  mascotName,
  level,
  bubbleText,
  mood,
  connected,
  mode,
  wechatReady,
  decryptedDbs,
  keysCount,
  backend,
  model,
  latencyLabel,
  completion,
  stats,
  syncing,
  onAction,
}: BuddyPanelProps) {
  const backendLabel = BACKEND_LABEL[backend] ?? backend;
  const completionLabel = formatPercent(completion);
  const completionBump = useValueBump(completionLabel);
  const todoBump = useValueBump(stats.todo);
  const highBump = useValueBump(stats.high);
  const doneBump = useValueBump(stats.done);
  return (
    <aside className="qq-buddy" aria-label="待办小蓝伙伴面板">
      <div className="qq-buddy__header">
        <span className="qq-buddy__header-icon">
          <EmblemIcon size={15} />
        </span>
        <span className="qq-buddy__header-title">小蓝助手</span>
      </div>

      <div className="qq-buddy__scroll">
        <div className={`qq-buddy__stage mood-${mood}`}>
          <span className="qq-buddy__cloud qq-buddy__cloud--a" aria-hidden="true" />
          <span className="qq-buddy__cloud qq-buddy__cloud--b" aria-hidden="true" />
          <span className="qq-buddy__star qq-buddy__star--a" aria-hidden="true" />
          <span className="qq-buddy__star qq-buddy__star--b" aria-hidden="true" />
          <span className="qq-buddy__star qq-buddy__star--c" aria-hidden="true" />
          <span className="qq-buddy__star qq-buddy__star--d" aria-hidden="true" />
          <Mascot size={136} mood={mood} className="qq-buddy__mascot" />
          {mode === 'live' && !connected ? <span className="qq-buddy__preview-tag is-warn">核心离线</span> : null}
        </div>

        <div className="qq-buddy__name-row">
          <span className={`qq-presence-dot ${mode === 'mock' ? 'is-mock' : connected ? 'is-online' : 'is-offline'}`} />
          <span className="qq-buddy__name">{mascotName}</span>
          <span className="qq-buddy__level-badge">
            <Glyph name="star" size={10} />
            {level}
          </span>
        </div>

        <div className="qq-buddy__bubble" role="status" aria-live="polite">
          <p className="qq-buddy__bubble-text">{bubbleText}</p>
          <span className="qq-buddy__bubble-tail" aria-hidden="true" />
        </div>

        <div className="qq-buddy__quick" role="group" aria-label="快捷操作">
          {QUICK_ACTIONS.map((action) => (
            <button
              key={action.id}
              type="button"
              className={`qq-buddy__quick-btn${action.id === 'sync' && syncing ? ' is-busy' : ''}`}
              onClick={() => onAction(action.id)}
              title={action.id === 'high' ? '筛选高优待办' : action.label}
            >
              <Glyph name={action.icon} size={16} className={action.id === 'sync' && syncing ? 'qq-spin' : undefined} />
              <span>{action.label}</span>
            </button>
          ))}
        </div>

        <section className="qq-buddy__card">
          <header className="qq-buddy__card-head">
            <Glyph name="database" size={14} />
            <span>我的状态 / 群聊雷达</span>
            <Glyph name="chevron-down" size={10} className="qq-buddy__card-caret" />
          </header>
          <dl className="qq-radar-list">
            <div className="qq-radar-list__row">
              <dt>本地数据库</dt>
              <dd>
                <span className={decryptedDbs > 0 ? 'ok' : 'warn'}>{decryptedDbs > 0 ? `已解密 ${decryptedDbs} 个` : '待解密'}</span>
                <span className="qq-radar-list__dim"> · 密钥 {keysCount} 把</span>
              </dd>
            </div>
            <div className="qq-radar-list__row">
              <dt>微信状态</dt>
              <dd className={wechatReady ? 'ok' : 'warn'}>{wechatReady ? '已就绪' : '未就绪'}</dd>
            </div>
            <div className="qq-radar-list__row">
              <dt>AI 引擎</dt>
              <dd>
                <span className="qq-engine-chip">{backendLabel}</span>
                <span className="qq-radar-list__model" title={model}>
                  {model || '未配置'}
                </span>
              </dd>
            </div>
            <div className="qq-radar-list__row">
              <dt>响应延迟</dt>
              <dd>{latencyLabel}</dd>
            </div>
          </dl>
          <div className="qq-gauge">
            <div className="qq-gauge__head">
              <span>待办完成度</span>
              <span className={`qq-gauge__value${completionBump ? ' is-bumping' : ''}`}>{completionLabel}</span>
            </div>
            <div className="qq-progress" role="progressbar" aria-valuenow={completion} aria-valuemin={0} aria-valuemax={100} aria-label="待办完成度">
              <span
                className="qq-progress__fill"
                data-scale-fill="true"
                style={{ transform: `scaleX(${Math.max(2, Math.min(100, completion)) / 100})` }}
              />
              <span className="qq-progress__gloss" />
            </div>
            <div className="qq-gauge__foot" style={{ fontVariantNumeric: 'tabular-nums' }}>
              <span className={todoBump ? 'is-bumping' : undefined}>待办 {stats.todo}</span>
              <span className={highBump ? 'is-bumping' : undefined}>高优 {stats.high}</span>
              <span className={doneBump ? 'is-bumping' : undefined}>完成 {stats.done}</span>
            </div>
          </div>
        </section>
      </div>
    </aside>
  );
};
