import type { Theme } from './types';
import qq2007Theme from './qq-2007';

export const DEFAULT_THEME_ID = 'qq-2007';

/** Registry of bundled themes. Adding a theme only requires registering it here. */
export const THEMES: Record<string, Theme> = {
  [qq2007Theme.manifest.id]: qq2007Theme,
};

export function listThemes(): Theme[] {
  return Object.values(THEMES);
}

export function getTheme(themeId?: string | null): Theme {
  const id = themeId ?? DEFAULT_THEME_ID;
  return THEMES[id] ?? THEMES[DEFAULT_THEME_ID]!;
}

/**
 * Apply a theme to the document root: sets `data-theme` + theme class so
 * tokens.css/skin.css selectors activate. Returns the resolved theme.
 */
export function applyTheme(themeId?: string | null): Theme {
  const theme = getTheme(themeId);
  if (typeof document !== 'undefined') {
    const root = document.documentElement;
    for (const existing of Object.keys(THEMES)) {
      root.classList.remove(`theme-${existing}`);
    }
    root.classList.add(`theme-${theme.manifest.id}`);
    root.dataset.theme = theme.manifest.id;
    root.style.setProperty('--theme-accent', theme.manifest.accent);
    root.style.setProperty('--theme-font', '"PingFang SC", "Hiragino Sans GB", "Helvetica Neue", sans-serif');
  }
  return theme;
}
