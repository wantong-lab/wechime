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

/** Comparable identifiers for one WeChat session (exact talker first, display name second). */
export function sessionKeys(talker: string | undefined | null, name: string | undefined | null): string[] {
  const keys: string[] = [];
  const t = (talker ?? '').trim();
  const n = (name ?? '').trim();
  if (t) keys.push(t);
  if (n && n !== t) keys.push(n);
  return keys;
}

/** True when a watch/ignore list contains the session by exact talker or legacy display name. */
export function sessionListHas(list: readonly string[], talker: string | undefined | null, name: string | undefined | null): boolean {
  return sessionKeys(talker, name).some((key) => list.includes(key));
}

/** Resolve a stored session identifier (talker ID or legacy name) to a display name. */
export function resolveSessionLabel(entry: string, names: ReadonlyMap<string, string>): string {
  return names.get(entry) ?? entry;
}

/**
 * Toggle a session in `watch` storing its exact `talker` ID. Removes legacy
 * display-name entries for the same session on toggle-off, and enforces
 * mutual exclusion with `ignore`.
 */
export function toggleWatchSessionEntry(
  watch: readonly string[],
  ignore: readonly string[],
  talker: string | undefined | null,
  name: string | undefined | null,
): SessionLists {
  const keys = sessionKeys(talker, name);
  if (keys.length === 0) return { watch: uniqueSessionNames(watch), ignore: uniqueSessionNames(ignore) };
  const target = (talker ?? '').trim() || (name ?? '').trim();
  const keySet = new Set(keys);
  if (keys.some((key) => watch.includes(key))) {
    return {
      watch: uniqueSessionNames(watch.filter((item) => !keySet.has(item))),
      ignore: uniqueSessionNames(ignore),
    };
  }
  return {
    watch: uniqueSessionNames([...watch.filter((item) => !keySet.has(item)), target]),
    ignore: uniqueSessionNames(ignore.filter((item) => !keySet.has(item))),
  };
}

/** Toggle a session in `ignore` storing its exact `talker` ID, mutually exclusive with `watch`. */
export function toggleIgnoreSessionEntry(
  watch: readonly string[],
  ignore: readonly string[],
  talker: string | undefined | null,
  name: string | undefined | null,
): SessionLists {
  const keys = sessionKeys(talker, name);
  if (keys.length === 0) return { watch: uniqueSessionNames(watch), ignore: uniqueSessionNames(ignore) };
  const target = (talker ?? '').trim() || (name ?? '').trim();
  const keySet = new Set(keys);
  if (keys.some((key) => ignore.includes(key))) {
    return {
      watch: uniqueSessionNames(watch),
      ignore: uniqueSessionNames(ignore.filter((item) => !keySet.has(item))),
    };
  }
  return {
    watch: uniqueSessionNames(watch.filter((item) => !keySet.has(item))),
    ignore: uniqueSessionNames([...ignore.filter((item) => !keySet.has(item)), target]),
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
