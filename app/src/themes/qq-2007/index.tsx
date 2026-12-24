import './tokens.css';
import './skin.css';
import './motion.css';
import tokensCssUrl from './tokens.css?url';
import skinCssUrl from './skin.css?url';
import manifestJson from './theme.json';
import type { Theme, ThemeManifest } from '../types';
import { QQ2007TitleBar } from './components/TitleBar';
import { RetroTopToolbar } from './components/Toolbar';
import { QQ2007Sidebar } from './components/Sidebar';
import { RetroBuddyPanel } from './components/BuddyPanel';
import { RetroStatusBar } from './components/StatusBar';
import { QQ2007FloatChrome, QQ2007Pill } from './components/FloatAndPill';
import { EmblemIcon, Mascot } from './icons';

export const qq2007Manifest = manifestJson as ThemeManifest;

/**
 * Retro QQ 2007 theme — 3-layer architecture:
 *   1. tokens.css  — design tokens (colors, gradients, radii, shadows)
 *   2. skin.css    — component skin (chrome, task cards, composer, settings)
 *   3. theme.json + slots — shell chrome slot bindings (TitleBar, Toolbar, ...)
 */
export const qq2007Theme: Theme = {
  manifest: qq2007Manifest,
  tokensCss: tokensCssUrl,
  skinCss: skinCssUrl,
  slots: {
    TitleBar: QQ2007TitleBar,
    Toolbar: RetroTopToolbar,
    Sidebar: QQ2007Sidebar,
    BuddyPanel: RetroBuddyPanel,
    StatusBar: RetroStatusBar,
    FloatChrome: QQ2007FloatChrome,
    Pill: QQ2007Pill,
    Mascot: ({ size = 150, mood = 'happy', className }) => <Mascot size={size} mood={mood} className={className} />,
    Emblem: ({ size = 20, className }) => <EmblemIcon size={size} className={className} />,
  },
};

export default qq2007Theme;
