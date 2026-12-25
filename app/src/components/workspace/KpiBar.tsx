import type { TaskStats } from '../../api/types';
import { useReducedMotion, useValueBump } from '../../motion';
import { formatPercent } from '../../utils/format';
import { Glyph } from '../../themes/qq-2007/icons';

export interface KpiBarProps {
  stats: TaskStats;
  completion: number;
  expired: number;
  advance: number;
}

function ProgressRing({ percent, size = 48 }: { percent: number; size?: number }) {
  const reducedMotion = useReducedMotion();
  const radius = 18;
  const circumference = 2 * Math.PI * radius;
  const clamped = Math.max(0, Math.min(100, percent));
  const offset = circumference - (clamped / 100) * circumference;
  return (
    <svg className="qq-ring" width={size} height={size} viewBox="0 0 48 48" aria-hidden="true">
      <defs>
        <linearGradient id="qq-ring-grad" x1="0" y1="0" x2="1" y2="1">
          <stop offset="0" stopColor="#67c0ff" />
          <stop offset="0.55" stopColor="#2d82e6" />
          <stop offset="1" stopColor="#1c5cc0" />
        </linearGradient>
      </defs>
      <circle cx="24" cy="24" r={radius} fill="#ffffff" stroke="#c9e0f7" strokeWidth="5" />
      <circle
        cx="24"
        cy="24"
        r={radius}
        fill="none"
        stroke="url(#qq-ring-grad)"
        strokeWidth="5"
        strokeLinecap="round"
        strokeDasharray={circumference}
        strokeDashoffset={offset}
        transform="rotate(-90 24 24)"
        style={reducedMotion ? undefined : { transition: 'stroke-dashoffset var(--qq-dur-smooth) var(--qq-ease-spring)' }}
      />
      <circle cx="24" cy="24" r="11" fill="#eef7ff" stroke="#bfdcf8" strokeWidth="0.8" />
    </svg>
  );
}

/** Compact retro KPI strip: 待办 / 高优 / 已完成 / 完成度迷你进度环. */
export function KpiBar({ stats, completion, expired, advance }: KpiBarProps) {
  const actionable = stats.todo + stats.done;
  const todoBump = useValueBump(stats.todo);
  const highBump = useValueBump(stats.high);
  const doneBump = useValueBump(stats.done);
  const expiredBump = useValueBump(expired);
  const completionBump = useValueBump(completion);

  return (
    <div className="qq-kpi" aria-label="待办统计">
      <div className="qq-kpi__tile qq-kpi__tile--todo">
        <span className="qq-kpi__label">
          <Glyph name="todo" size={14} />
          待办
        </span>
        <strong className={`qq-kpi__value${todoBump ? ' is-bumping' : ''}`}>{stats.todo}</strong>
      </div>
      <div className={`qq-kpi__tile qq-kpi__tile--high${stats.high > 0 ? ' is-hot' : ''}`}>
        <span className="qq-kpi__label">
          <Glyph name="high" size={14} />
          高优
        </span>
        <strong className={`qq-kpi__value${highBump ? ' is-bumping' : ''}`}>{stats.high}</strong>
      </div>
      <div className="qq-kpi__tile qq-kpi__tile--done">
        <span className="qq-kpi__label">
          <Glyph name="done" size={14} />
          已完成
        </span>
        <strong className={`qq-kpi__value${doneBump ? ' is-bumping' : ''}`}>{stats.done}</strong>
      </div>
      <div className="qq-kpi__tile qq-kpi__tile--urgent">
        <span className="qq-kpi__label" title="已过期 / 提前提醒中的待办">
          <Glyph name="expired" size={14} />
          过期/提醒
        </span>
        <strong className={`qq-kpi__value${expiredBump ? ' is-bumping' : ''}`}>
          <span className={expired > 0 ? 'is-expired' : undefined}>{expired}</span>
          <small>/{advance}</small>
        </strong>
      </div>
      <div className="qq-kpi__ring-wrap">
        <ProgressRing percent={completion} />
        <div className="qq-kpi__ring-text">
          <span className="qq-kpi__ring-label">完成度</span>
          <strong className={`qq-kpi__ring-value${completionBump ? ' is-bumping' : ''}`}>
            {formatPercent(completion)}
          </strong>
          <span className="qq-kpi__ring-sub">
            {stats.done}/{actionable} 条
          </span>
        </div>
      </div>
    </div>
  );
}

export default KpiBar;
