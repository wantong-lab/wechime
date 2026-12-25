import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import './styles/base.css';
import { App } from './App';
import { isTauriRuntime } from './api/client';
import { syncEffectiveColorScheme } from './motion';

const disposeColorScheme = syncEffectiveColorScheme();
if (import.meta.hot) {
  import.meta.hot.dispose(disposeColorScheme);
}

if (typeof document !== 'undefined') {
  document.documentElement.classList.toggle('is-browser-preview', !isTauriRuntime());
}

const container = document.getElementById('root');
if (container) {
  createRoot(container).render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
}
