import type { WechatSession } from '../api/types';

export interface SessionLists {
  watch: string[];
  ignore: string[];
}

/** Trim, drop empty entries and dedupe while preserving order. */
export function uniqueSessionNames(names: readonly string[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const raw of names) {
    const name = raw.trim();
    if (!name || seen.has(name)) continue;
    seen.add(name);
    out.push(name);
  }
  return out;
}

/** Parse the newline/comma separated textarea text into a deduped list. */
export function parseSessionList(text: string): string[] {
  return uniqueSessionNames(text.split(/[\n,，]/));
}

/**
 * Toggle a session in the watch list.
 * - Not watched → add to watch and remove from ignore (mutual exclusion).
 * - Already watched → remove from watch.
 */
export function toggleWatchSession(watch: readonly string[], ignore: readonly string[], name: string): SessionLists {
  const target = name.trim();
  if (!target) return { watch: uniqueSessionNames(watch), ignore: uniqueSessionNames(ignore) };
  if (watch.includes(target)) {
    return { watch: watch.filter((item) => item !== target), ignore: uniqueSessionNames(ignore) };
  }
  return {
    watch: uniqueSessionNames([...watch, target]),
    ignore: ignore.filter((item) => item !== target),
  };
}

/**
 * Toggle a session in the ignore list.
 * - Not ignored → add to ignore and remove from watch (mutual exclusion).
 * - Already ignored → remove from ignore.
 */
export function toggleIgnoreSession(watch: readonly string[], ignore: readonly string[], name: string): SessionLists {
  const target = name.trim();
  if (!target) return { watch: uniqueSessionNames(watch), ignore: uniqueSessionNames(ignore) };
  if (ignore.includes(target)) {
    return { watch: uniqueSessionNames(watch), ignore: ignore.filter((item) => item !== target) };
  }
  return {
    watch: watch.filter((item) => item !== target),
    ignore: uniqueSessionNames([...ignore, target]),
  };
}

/** Filter the WeChat session list by name / talker and the groups-only toggle. */
export function filterWechatSessions(
  sessions: readonly WechatSession[],
  query: string,
  groupsOnly: boolean,
): WechatSession[] {
  const q = query.trim().toLowerCase();
  return sessions.filter((session) => {
    if (groupsOnly && !session.isGroup) return false;
    if (!q) return true;
    return `${session.name}\n${session.talker}`.toLowerCase().includes(q);
  });
}
