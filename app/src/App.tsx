import { useEffect } from 'react';
import { DEFAULT_THEME_ID, applyTheme } from './themes/registry';
import { ThemeProvider } from './themes/ThemeContext';
import { parseRouteHash, useAppStore } from './stores/appStore';
import { MainWindow } from './views/MainWindow';
import { FloatWindow } from './components/float/FloatWindow';
import { PillWindow } from './components/pill/PillWindow';

export function App() {
  const route = useAppStore((state) => state.route);
  const setRoute = useAppStore((state) => state.setRoute);
  const bootstrap = useAppStore((state) => state.bootstrap);

  useEffect(() => {
    applyTheme(DEFAULT_THEME_ID);
    void bootstrap();
  }, [bootstrap]);

  useEffect(() => {
    const syncFromHash = (): void => {
      const next = parseRouteHash(window.location.hash);
      if (next) setRoute(next);
    };
    syncFromHash();
    window.addEventListener('hashchange', syncFromHash);
    return () => window.removeEventListener('hashchange', syncFromHash);
  }, [setRoute]);

  useEffect(() => {
    if (typeof document !== 'undefined') {
      document.documentElement.dataset.window = route;
    }
  }, [route]);

  return (
    <ThemeProvider themeId={DEFAULT_THEME_ID}>
      {route === 'pill' ? <PillWindow /> : route === 'float' ? <FloatWindow /> : <MainWindow />}
    </ThemeProvider>
  );
}

export default App;
