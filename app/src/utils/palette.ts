import type { Task } from '../api/types';
import { sortTasks } from './tasks';

export interface PaletteActionLike {
  label: string;
  hint?: string;
  keywords?: string;
}

export interface QuickCreateQuery {
  /** True when the input starts with the `>` prefix. */
  isQuickCreate: boolean;
  /** Remaining title text after stripping the `>` prefix (trimmed). */
  title: string;
}

/** Parse `> 标题` quick-create syntax, falling back to the full query. */
export function parseQuickCreateQuery(raw: string): QuickCreateQuery {
  const trimmed = raw.trim();
  if (trimmed.startsWith('>')) {
    return { isQuickCreate: true, title: trimmed.slice(1).trim() };
  }
  return { isQuickCreate: false, title: trimmed };
}

/** Case-insensitive in-order subsequence match (fuzzy fallback for short queries). */
export function fuzzySubsequence(haystack: string, needle: string): boolean {
  const target = needle.trim().toLowerCase();
  if (!target) return true;
  const text = haystack.toLowerCase();
  let index = 0;
  for (const ch of text) {
    if (ch === target[index]) {
      index += 1;
      if (index === target.length) return true;
    }
  }
  return false;
}

/**
 * Score a task against a palette query. Direct substring hits on title, detail
 * and chat name outrank fuzzy subsequence matches; 0 means no match.
 */
export function taskMatchScore(task: Task, query: string): number {
  const q = query.trim().toLowerCase();
  if (!q) return 1;
  const title = task.title.toLowerCase();
  const detail = task.detail.toLowerCase();
  const chat = (task.chatName ?? '').toLowerCase();

  let best = 0;
  if (title.includes(q)) best = Math.max(best, q.length === title.length ? 140 : title.startsWith(q) ? 120 : 100);
  if (chat.includes(q)) best = Math.max(best, chat.startsWith(q) ? 95 : 85);
  if (detail.includes(q)) best = Math.max(best, 70);
  if (best > 0) return best;

  if (q.length >= 2 && fuzzySubsequence(title, q)) return 45;
  if (q.length >= 2 && fuzzySubsequence(chat, q)) return 30;
  if (q.length >= 2 && fuzzySubsequence(detail, q)) return 20;
  return 0;
}

/**
 * Filter and rank live tasks for the command palette. Empty queries return the
 * top smart-sorted active tasks (up to `limit`).
 */
export function searchPaletteTasks(tasks: readonly Task[], query: string, limit = 12): Task[] {
  const q = query.trim();
  if (!q) {
    return sortTasks(
      tasks.filter((task) => task.status !== 'dismissed'),
      'smart',
    ).slice(0, limit);
  }
  const ordered = sortTasks(tasks, 'smart');
  const ranked = ordered
    .map((task, order) => ({ task, order, score: taskMatchScore(task, q) }))
    .filter((entry) => entry.score > 0)
    .sort((a, b) => b.score - a.score || a.order - b.order);
  return ranked.slice(0, limit).map((entry) => entry.task);
}

/** Filter quick actions by label, hint and optional search keywords. */
export function filterPaletteActions<T extends PaletteActionLike>(actions: readonly T[], query: string): T[] {
  const q = query.trim().toLowerCase();
  if (!q) return [...actions];
  return actions.filter((action) => {
    const haystack = `${action.label}\n${action.hint ?? ''}\n${action.keywords ?? ''}`.toLowerCase();
    if (haystack.includes(q)) return true;
    return q.length >= 2 && fuzzySubsequence(action.label, q);
  });
}
