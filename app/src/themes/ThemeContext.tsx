import { createContext, useContext, useMemo, type ReactNode } from 'react';
import { DEFAULT_THEME_ID, applyTheme, getTheme } from './registry';
import type { Theme, ThemeSlots } from './types';

const ThemeContext = createContext<Theme>(getTheme(DEFAULT_THEME_ID));

export interface ThemeProviderProps {
  themeId?: string;
  children: ReactNode;
}

export function ThemeProvider({ themeId = DEFAULT_THEME_ID, children }: ThemeProviderProps) {
  const theme = useMemo(() => applyTheme(themeId), [themeId]);
  return <ThemeContext.Provider value={theme}>{children}</ThemeContext.Provider>;
}

export function useTheme(): Theme {
  return useContext(ThemeContext);
}

export function useThemeSlots(): ThemeSlots {
  return useContext(ThemeContext).slots;
}
