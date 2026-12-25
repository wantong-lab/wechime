import { useId } from 'react';
import type { BuddyMood } from '../types';

export type GlyphName =
  | 'new'
  | 'tasks'
  | 'sync'
  | 'lookback'
  | 'settings'
  | 'float'
  | 'pill'
  | 'search'
  | 'folder'
  | 'star'
  | 'mail'
  | 'shield'
  | 'clock'
  | 'check'
  | 'trash'
  | 'chevron-down'
  | 'chevron-right'
  | 'pin'
  | 'minimize'
  | 'maximize'
  | 'restore'
  | 'close'
  | 'all'
  | 'todo'
  | 'high'
  | 'expired'
  | 'advance'
  | 'done'
  | 'wechat'
  | 'manual'
  | 'bot'
  | 'database'
  | 'sparkle'
  | 'refresh'
  | 'open'
  | 'collapse'
  | 'lock'
  | 'calendar'
  | 'send'
  | 'key'
  | 'chat'
  | 'file';

interface GlyphProps {
  name: GlyphName;
  size?: number;
  className?: string;
}

/** Classic QQ 2007 style glossy glyphs — crisp custom SVG, no external assets. */
export function Glyph({ name, size = 18, className }: GlyphProps) {
  const common = {
    width: size,
    height: size,
    viewBox: '0 0 24 24',
    className: className ? `qq-glyph ${className}` : 'qq-glyph',
    'aria-hidden': true as const,
    focusable: 'false' as const,
  };
  switch (name) {
    case 'new':
      return (
        <svg {...common}>
          <defs>
            <linearGradient id="qq-g-paper" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0" stopColor="#ffffff" />
              <stop offset="1" stopColor="#d9e9fb" />
            </linearGradient>
            <linearGradient id="qq-g-pencil" x1="0" y1="0" x2="1" y2="1">
              <stop offset="0" stopColor="#ffd25e" />
              <stop offset="1" stopColor="#f08b1d" />
            </linearGradient>
          </defs>
          <rect x="4.5" y="3" width="13" height="17.5" rx="2.2" fill="#2f78d8" stroke="#1c56a8" strokeWidth="1" />
          <rect x="6.5" y="5.2" width="9" height="14" rx="1.2" fill="url(#qq-g-paper)" />
          <path d="M8.5 8.6h5M8.5 11.4h5M8.5 14.2h3.4" stroke="#7ba4d8" strokeWidth="1.3" strokeLinecap="round" />
          <path d="M14.2 14.8l5.5-8.2 2.1 1.7-5.1 8.3-2.9.9.4-2.7z" fill="url(#qq-g-pencil)" stroke="#a8570b" strokeWidth="0.9" strokeLinejoin="round" />
          <path d="M19.7 6.6l-1.9 3.1 2.1 1.7 1.9-3.1z" fill="#ffe6a1" opacity="0.85" />
        </svg>
      );
    case 'tasks':
      return (
        <svg {...common}>
          <defs>
            <linearGradient id="qq-g-clip" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0" stopColor="#bfe2ff" />
              <stop offset="1" stopColor="#4b94ea" />
            </linearGradient>
          </defs>
          <rect x="4" y="5" width="16" height="16.5" rx="2.2" fill="url(#qq-g-clip)" stroke="#1f5fb8" strokeWidth="1" />
          <rect x="6.4" y="8.4" width="11.2" height="10.8" rx="1" fill="#fdfefe" />
          <rect x="8" y="2.6" width="8" height="4.2" rx="1.6" fill="#ffd66b" stroke="#b97a12" strokeWidth="0.9" />
          <rect x="9.5" y="3.8" width="5" height="1.4" rx="0.7" fill="#fff3c9" />
          <path d="M8.6 11.6l1.4 1.4 2.3-2.6" fill="none" stroke="#24934d" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M13.6 11.4h2.7M8.6 15.6h7.3" stroke="#6b9bd6" strokeWidth="1.3" strokeLinecap="round" />
        </svg>
      );
    case 'sync':
      return (
        <svg {...common}>
          <defs>
            <linearGradient id="qq-g-sync" x1="0" y1="0" x2="1" y2="1">
              <stop offset="0" stopColor="#8fd4ff" />
              <stop offset="0.5" stopColor="#338df0" />
              <stop offset="1" stopColor="#1d5fc4" />
            </linearGradient>
          </defs>
          <circle cx="12" cy="12" r="9.4" fill="url(#qq-g-sync)" stroke="#174c9d" strokeWidth="1.1" />
          <path d="M7 11.3a5.2 5.2 0 0 1 9-2.6" fill="none" stroke="#ffffff" strokeWidth="2" strokeLinecap="round" />
          <path d="M16.3 6.2l.2 3-2.9-.3" fill="none" stroke="#ffffff" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M17 12.7a5.2 5.2 0 0 1-9 2.6" fill="none" stroke="#d7efff" strokeWidth="2" strokeLinecap="round" />
          <path d="M7.7 17.8l-.2-3 2.9.3" fill="none" stroke="#d7efff" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
          <ellipse cx="9.2" cy="6.9" rx="3.4" ry="1.5" fill="#ffffff" opacity="0.32" />
        </svg>
      );
    case 'lookback':
      return (
        <svg {...common}>
          <defs>
            <linearGradient id="qq-g-lookback" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0" stopColor="#fff7dd" />
              <stop offset="1" stopColor="#ffd371" />
            </linearGradient>
          </defs>
          <circle cx="12" cy="12" r="9.2" fill="url(#qq-g-lookback)" stroke="#c38a1f" strokeWidth="1.1" />
          <circle cx="12" cy="12" r="6.6" fill="#fffdf5" stroke="#e2b250" strokeWidth="1" />
          <path d="M12 8.1v4.2l2.8 1.7" fill="none" stroke="#2a72cf" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M18.5 4.6l.4 3.4-3.3-.5" fill="none" stroke="#2a72cf" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M19 7.5a8.3 8.3 0 0 0-3.1-3" fill="none" stroke="#2a72cf" strokeWidth="1.8" strokeLinecap="round" />
        </svg>
      );
    case 'settings':
      return (
        <svg {...common}>
          <defs>
            <linearGradient id="qq-g-gear" x1="0" y1="0" x2="1" y2="1">
              <stop offset="0" stopColor="#c9ecff" />
              <stop offset="0.5" stopColor="#4b9bef" />
              <stop offset="1" stopColor="#1f5fc2" />
            </linearGradient>
            <linearGradient id="qq-g-gear-core" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0" stopColor="#ffffff" />
              <stop offset="1" stopColor="#bfe0ff" />
            </linearGradient>
          </defs>
          <path
            d="M10.2 2.6h3.6l.6 2.5c.6.2 1.2.5 1.7.9l2.4-.9 1.8 3.1-1.8 1.8c.1.6.1 1.3 0 1.9l1.8 1.8-1.8 3.1-2.4-.9c-.5.4-1.1.7-1.7.9l-.6 2.5h-3.6l-.6-2.5c-.6-.2-1.2-.5-1.7-.9l-2.4.9-1.8-3.1 1.8-1.8a8 8 0 0 1 0-1.9L3.9 8.2l1.8-3.1 2.4.9c.5-.4 1.1-.7 1.7-.9l.4-2.5z"
            fill="url(#qq-g-gear)"
            stroke="#174c9d"
            strokeWidth="1"
            strokeLinejoin="round"
          />
          <circle cx="12" cy="12.1" r="3.2" fill="url(#qq-g-gear-core)" stroke="#1d5fc0" strokeWidth="1" />
          <path d="M12 10.3v1.9l1.5.9" fill="none" stroke="#2b7ee0" strokeWidth="1.2" strokeLinecap="round" />
          <ellipse cx="9.2" cy="5.4" rx="2.2" ry="1" fill="#ffffff" opacity="0.5" />
        </svg>
      );
    case 'float':
      return (
        <svg {...common}>
          <defs>
            <linearGradient id="qq-g-win" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0" stopColor="#8fd4ff" />
              <stop offset="0.28" stopColor="#3c93ef" />
              <stop offset="1" stopColor="#1f64c6" />
            </linearGradient>
          </defs>
          <rect x="2.6" y="4" width="18.8" height="16" rx="2.4" fill="url(#qq-g-win)" stroke="#174c9d" strokeWidth="1.1" />
          <rect x="4.4" y="6.2" width="15.2" height="11.8" rx="1.3" fill="#fcfeff" />
          <rect x="4.4" y="6.2" width="15.2" height="2.8" rx="1.2" fill="#2d7ee0" opacity="0.88" />
          <circle cx="6.3" cy="7.55" r="0.6" fill="#fff" opacity="0.85" />
          <path d="M12 9.9l1 2 2.2.3-1.6 1.5.4 2.2-2-1.1-2 1.1.4-2.2-1.6-1.5 2.2-.3z" fill="#ffd45e" stroke="#c18a16" strokeWidth="0.6" strokeLinejoin="round" />
          <path d="M5.3 4.9h13.4" stroke="#ffffff" strokeWidth="1" strokeLinecap="round" opacity="0.45" />
        </svg>
      );
    case 'pill':
      return (
        <svg {...common}>
          <defs>
            <linearGradient id="qq-g-capsule" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0" stopColor="#b9ecff" />
              <stop offset="0.45" stopColor="#3d97f0" />
              <stop offset="1" stopColor="#1b5cc0" />
            </linearGradient>
          </defs>
          <rect x="2.2" y="7" width="19.6" height="10" rx="5" fill="url(#qq-g-capsule)" stroke="#154794" strokeWidth="1.1" />
          <path d="M5.6 9.1h12.8" stroke="#ffffff" strokeWidth="1.6" strokeLinecap="round" opacity="0.55" />
          <circle cx="7.6" cy="12.4" r="2.1" fill="#ffffff" opacity="0.92" />
          <path d="M9 12.8l1.4 1.3 2-2.3" fill="none" stroke="#1f76dc" strokeWidth="1.3" strokeLinecap="round" strokeLinejoin="round" />
          <circle cx="17.4" cy="12.2" r="1.5" fill="#52e07c" stroke="#1a8f44" strokeWidth="0.6" />
        </svg>
      );
    case 'search':
      return (
        <svg {...common}>
          <circle cx="10.6" cy="10.4" r="5.9" fill="#e9f6ff" stroke="#3f78bd" strokeWidth="1.9" />
          <circle cx="10.6" cy="10.4" r="3.6" fill="#d4e9ff" opacity="0.7" />
          <path d="M8.2 7.7a4.1 4.1 0 0 1 2.6-1" fill="none" stroke="#ffffff" strokeWidth="1.5" strokeLinecap="round" />
          <path d="M15 14.8l4.6 4.6" stroke="#2c5f9f" strokeWidth="2.7" strokeLinecap="round" />
          <path d="M15.4 15.2l3.7 3.7" stroke="#7fb2e8" strokeWidth="1" strokeLinecap="round" />
        </svg>
      );
    case 'folder':
      return (
        <svg {...common}>
          <defs>
            <linearGradient id="qq-g-folder" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0" stopColor="#ffe78f" />
              <stop offset="0.5" stopColor="#ffc63f" />
              <stop offset="1" stopColor="#e79a18" />
            </linearGradient>
          </defs>
          <path d="M2.6 6.2c0-1 .8-1.8 1.8-1.8h4.4l2 2.1h7.8c1 0 1.8.8 1.8 1.8v2H2.6v-4.1z" fill="#eaa72a" stroke="#b06f0c" strokeWidth="1" strokeLinejoin="round" />
          <rect x="2.6" y="8.6" width="18.8" height="10.6" rx="1.6" fill="url(#qq-g-folder)" stroke="#b06f0c" strokeWidth="1" />
          <path d="M4.6 10.5h14.8" stroke="#fff3bf" strokeWidth="1.2" strokeLinecap="round" opacity="0.8" />
        </svg>
      );
    case 'star':
      return (
        <svg {...common}>
          <defs>
            <linearGradient id="qq-g-star" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0" stopColor="#fff3b0" />
              <stop offset="0.5" stopColor="#ffd24d" />
              <stop offset="1" stopColor="#f0a51c" />
            </linearGradient>
          </defs>
          <path d="M12 2.6l2.8 6 6.5.8-4.8 4.5 1.2 6.5L12 17.2l-5.7 3.2 1.2-6.5L2.7 9.4l6.5-.8z" fill="url(#qq-g-star)" stroke="#b47a0d" strokeWidth="1.1" strokeLinejoin="round" />
          <path d="M12 4.8l1.7 3.8" stroke="#fffbe6" strokeWidth="1.2" strokeLinecap="round" opacity="0.85" />
        </svg>
      );
    case 'mail':
      return (
        <svg {...common}>
          <rect x="2.6" y="5.4" width="18.8" height="13.2" rx="2" fill="#fdfeff" stroke="#3c79c4" strokeWidth="1.2" />
          <path d="M3.4 6.6l8.6 6.6 8.6-6.6" fill="none" stroke="#4c96e8" strokeWidth="1.6" strokeLinejoin="round" />
          <path d="M3.4 17.4l6-5.2M20.6 17.4l-6-5.2" fill="none" stroke="#b7d7f7" strokeWidth="1.2" strokeLinecap="round" />
        </svg>
      );
    case 'shield':
      return (
        <svg {...common}>
          <defs>
            <linearGradient id="qq-g-shield" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0" stopColor="#a8f2b8" />
              <stop offset="0.5" stopColor="#39bd61" />
              <stop offset="1" stopColor="#1b8c42" />
            </linearGradient>
          </defs>
          <path d="M12 2.4l8 2.8v5.9c0 5-3.3 8.7-8 10.5-4.7-1.8-8-5.5-8-10.5V5.2z" fill="url(#qq-g-shield)" stroke="#146b33" strokeWidth="1.1" strokeLinejoin="round" />
          <path d="M8.1 11.9l2.7 2.7 5.2-5.7" fill="none" stroke="#ffffff" strokeWidth="2.1" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M12 3.7l6.2 2.2" stroke="#e6ffe9" strokeWidth="1.1" strokeLinecap="round" opacity="0.75" />
        </svg>
      );
    case 'clock':
      return (
        <svg {...common}>
          <circle cx="12" cy="12" r="9.1" fill="#fdfeff" stroke="#3a79c7" strokeWidth="1.6" />
          <circle cx="12" cy="12" r="7.3" fill="#eaf5ff" />
          <path d="M12 7.4v4.9l3.2 1.9" fill="none" stroke="#2265bf" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" />
          <circle cx="12" cy="12" r="1" fill="#2265bf" />
        </svg>
      );
    case 'check':
      return (
        <svg {...common}>
          <path
            className="qq-check-path"
            pathLength={1}
            d="M4.5 12.6l4.7 4.8L19.6 6.8"
            fill="none"
            stroke="currentColor"
            strokeWidth="2.6"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </svg>
      );
    case 'trash':
      return (
        <svg {...common}>
          <path d="M5.4 7.2h13.2l-1 12.2a1.6 1.6 0 0 1-1.6 1.4H8a1.6 1.6 0 0 1-1.6-1.4z" fill="#eef5fd" stroke="#5f88b8" strokeWidth="1.2" strokeLinejoin="round" />
          <path d="M4 6.6h16" stroke="#5f88b8" strokeWidth="1.8" strokeLinecap="round" />
          <path d="M9.4 4.2h5.2a1 1 0 0 1 1 1v1.4H8.4V5.2a1 1 0 0 1 1-1z" fill="#cfe3fa" stroke="#5f88b8" strokeWidth="1.1" />
          <path d="M9.8 10.2l.3 7M14.2 10.2l-.3 7" stroke="#8fb2d9" strokeWidth="1.3" strokeLinecap="round" />
        </svg>
      );
    case 'chevron-down':
      return (
        <svg {...common}>
          <path d="M6 9.2l6 6.2 6-6.2" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
        </svg>
      );
    case 'chevron-right':
      return (
        <svg {...common}>
          <path d="M9 6l6 6-6 6" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
        </svg>
      );
    case 'pin':
      return (
        <svg {...common}>
          <path d="M14.8 3.6l5.6 5.6-2 2-1.3-.4-3.5 3.5.5 2.7-1.5 1.5-4-4-5.2 5.2-1-.8 5.2-5.4-4-4 1.5-1.5 2.7.5 3.5-3.5-.4-1.3z" fill="#ffd25e" stroke="#a56a0b" strokeWidth="1.1" strokeLinejoin="round" />
          <path d="M14.4 5.8l3.8 3.8" stroke="#fff3c4" strokeWidth="1.1" strokeLinecap="round" />
        </svg>
      );
    case 'minimize':
      return (
        <svg {...common}>
          <path d="M5 16.5h14" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" />
        </svg>
      );
    case 'maximize':
      return (
        <svg {...common}>
          <rect x="5.5" y="5.5" width="13" height="13" rx="1.2" fill="none" stroke="currentColor" strokeWidth="2.1" />
          <path d="M5.5 8.5h13" stroke="currentColor" strokeWidth="2.1" />
        </svg>
      );
    case 'restore':
      return (
        <svg {...common}>
          <rect x="4.5" y="7.5" width="10" height="10" rx="1" fill="none" stroke="currentColor" strokeWidth="1.9" />
          <path d="M8.5 5.5h9a1 1 0 0 1 1 1v9" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" />
        </svg>
      );
    case 'close':
      return (
        <svg {...common}>
          <path d="M6.5 6.5l11 11M17.5 6.5l-11 11" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" />
        </svg>
      );
    case 'all':
      return (
        <svg {...common}>
          <rect x="4" y="4" width="7.2" height="7.2" rx="1.6" fill="#78b8f5" stroke="#2468c2" strokeWidth="1" />
          <rect x="12.8" y="4" width="7.2" height="7.2" rx="1.6" fill="#ffd66b" stroke="#b97a12" strokeWidth="1" />
          <rect x="4" y="12.8" width="7.2" height="7.2" rx="1.6" fill="#a8e6b4" stroke="#1f8a44" strokeWidth="1" />
          <rect x="12.8" y="12.8" width="7.2" height="7.2" rx="1.6" fill="#f3a7b8" stroke="#b14a62" strokeWidth="1" />
        </svg>
      );
    case 'todo':
      return (
        <svg {...common}>
          <rect x="4" y="4" width="16" height="16" rx="3.2" fill="#eaf5ff" stroke="#2f78d8" strokeWidth="1.4" />
          <path d="M8 12.2l2.6 2.6 5.4-6" fill="none" stroke="#24934d" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
        </svg>
      );
    case 'high':
      return (
        <svg {...common}>
          <path d="M6.4 3.4v18" stroke="#8a5a12" strokeWidth="1.8" strokeLinecap="round" />
          <path d="M7.4 4.4h11.2l-2.6 4.2 2.6 4.2H7.4z" fill="#f05a67" stroke="#b02433" strokeWidth="1.1" strokeLinejoin="round" />
          <path d="M8.6 5.5h7.2" stroke="#ffd0d4" strokeWidth="1.1" strokeLinecap="round" opacity="0.8" />
        </svg>
      );
    case 'expired':
      return (
        <svg {...common}>
          <circle cx="12" cy="12" r="9" fill="#fff0f2" stroke="#d96778" strokeWidth="1.5" />
          <path d="M12 7v5.6l3.4 2" fill="none" stroke="#c04256" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round" />
          <circle cx="17.8" cy="6.4" r="2.6" fill="#e85567" />
          <path d="M17.8 5.2v1.6" stroke="#fff" strokeWidth="1.1" strokeLinecap="round" />
        </svg>
      );
    case 'advance':
      return (
        <svg {...common}>
          <path d="M12 2.8a9.2 9.2 0 1 0 9 10.6" fill="#fff8e2" stroke="#c9952c" strokeWidth="1.5" strokeLinecap="round" />
          <path d="M12 7.2V12l3.1 1.9" fill="none" stroke="#b57415" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M19.8 3.2l.7 2.9-2.9.1" fill="none" stroke="#c9952c" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M20.1 5.8a8.9 8.9 0 0 0-2.7-2.4" fill="none" stroke="#c9952c" strokeWidth="1.6" strokeLinecap="round" />
        </svg>
      );
    case 'done':
      return (
        <svg {...common}>
          <circle cx="12" cy="12" r="9.1" fill="#e4f8e9" stroke="#2c9c55" strokeWidth="1.5" />
          <path d="M7.6 12.3l3 3 5.8-6.4" fill="none" stroke="#1f8a44" strokeWidth="2.1" strokeLinecap="round" strokeLinejoin="round" />
        </svg>
      );
    case 'wechat':
      return (
        <svg {...common}>
          <path d="M3.2 10.6c0-3.4 3.2-6.1 7.1-6.1 3.9 0 7.1 2.7 7.1 6.1s-3.2 6.1-7.1 6.1c-.7 0-1.4-.1-2-.2L5.2 18l.8-2.6A5.9 5.9 0 0 1 3.2 10.6z" fill="#57c05f" stroke="#1f7a34" strokeWidth="1.1" strokeLinejoin="round" />
          <path d="M14.4 13.6c0-2.6 2.5-4.7 5.6-4.7.5 0 1 0 1.4.1-.7-1.9-3-3.2-5.7-3.2" fill="none" opacity="0" />
          <circle cx="7.4" cy="10.1" r="1" fill="#ffffff" />
          <circle cx="11.6" cy="10.1" r="1" fill="#ffffff" />
          <path d="M8.6 15.9h4.8l1.6 1.9-.4-2" fill="#57c05f" stroke="#1f7a34" strokeWidth="0.8" />
        </svg>
      );
    case 'manual':
      return (
        <svg {...common}>
          <path d="M5 4.6h10.8l3.2 3.2v11.6a1.4 1.4 0 0 1-1.4 1.4H5a1.4 1.4 0 0 1-1.4-1.4V6a1.4 1.4 0 0 1 1.4-1.4z" fill="#fdfeff" stroke="#5f88b8" strokeWidth="1.2" strokeLinejoin="round" />
          <path d="M15.6 4.6v3.4h3.4" fill="#dcebfa" stroke="#5f88b8" strokeWidth="1.1" strokeLinejoin="round" />
          <path d="M7.4 11.2h7.4M7.4 14h7.4M7.4 16.8h4.4" stroke="#8fb2d9" strokeWidth="1.3" strokeLinecap="round" />
        </svg>
      );
    case 'bot':
      return (
        <svg {...common}>
          <rect x="4.6" y="7.4" width="14.8" height="11.2" rx="3.2" fill="#6fc0ff" stroke="#1d5fc0" strokeWidth="1.1" />
          <rect x="6.8" y="9.8" width="10.4" height="5.6" rx="2.6" fill="#12346c" />
          <path d="M10 11.6l1.2 1-1.2 1M13.6 12.6h1.8" fill="none" stroke="#7ce7ff" strokeWidth="1.3" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M12 4.2v3.2" stroke="#1d5fc0" strokeWidth="1.4" strokeLinecap="round" />
          <circle cx="12" cy="3.6" r="1.3" fill="#ffd45e" stroke="#b47a0d" strokeWidth="0.6" />
        </svg>
      );
    case 'database':
      return (
        <svg {...common}>
          <ellipse cx="12" cy="5.6" rx="7.4" ry="2.8" fill="#bfe3ff" stroke="#2b6fbf" strokeWidth="1.1" />
          <path d="M4.6 5.6v6c0 1.6 3.3 2.8 7.4 2.8s7.4-1.2 7.4-2.8v-6" fill="#6fb5f2" stroke="#2b6fbf" strokeWidth="1.1" />
          <path d="M4.6 11.6v6c0 1.6 3.3 2.8 7.4 2.8s7.4-1.2 7.4-2.8v-6" fill="#4a95e8" stroke="#2b6fbf" strokeWidth="1.1" />
          <path d="M4.8 8.2c1.3 1.1 4 1.8 7.2 1.8s5.9-.7 7.2-1.8" fill="none" stroke="#e2f3ff" strokeWidth="1" opacity="0.8" />
        </svg>
      );
    case 'sparkle':
      return (
        <svg {...common}>
          <path d="M12 2.8l2 6.4 6.6 2.2-6.6 2.4-2 6.4-2-6.4-6.6-2.4 6.6-2.2z" fill="#ffe07a" stroke="#c99a25" strokeWidth="0.9" strokeLinejoin="round" />
        </svg>
      );
    case 'refresh':
      return (
        <svg {...common}>
          <path d="M19 12a7 7 0 1 1-2.1-5" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" />
          <path d="M17.6 3.6l.5 3.8-3.8-.4" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
        </svg>
      );
    case 'open':
      return (
        <svg {...common}>
          <path d="M13.4 5H19v5.6" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M19 5l-8 8" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" />
          <path d="M17.4 14v4.2a1.4 1.4 0 0 1-1.4 1.4H5.8a1.4 1.4 0 0 1-1.4-1.4V8a1.4 1.4 0 0 1 1.4-1.4H10" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" />
        </svg>
      );
    case 'collapse':
      return (
        <svg {...common}>
          <path d="M5 9.2l7 5.8 7-5.8" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M5 5.2h14" stroke="currentColor" strokeWidth="2" strokeLinecap="round" opacity="0.55" />
        </svg>
      );
    case 'lock':
      return (
        <svg {...common}>
          <rect x="5" y="10.4" width="14" height="10.2" rx="2.2" fill="#ffd66b" stroke="#a56a0b" strokeWidth="1.1" />
          <path d="M8 10.2V8a4 4 0 0 1 8 0v2.2" fill="none" stroke="#8c6a22" strokeWidth="1.9" strokeLinecap="round" />
          <circle cx="12" cy="15" r="1.5" fill="#8a5a12" />
          <path d="M12 16.2v2" stroke="#8a5a12" strokeWidth="1.4" strokeLinecap="round" />
        </svg>
      );
    case 'calendar':
      return (
        <svg {...common}>
          <rect x="3.6" y="5.4" width="16.8" height="15" rx="2.2" fill="#fdfeff" stroke="#3c79c4" strokeWidth="1.2" />
          <path d="M3.6 9.6h16.8" stroke="#3c79c4" strokeWidth="1.2" />
          <path d="M3.8 7.4a2 2 0 0 1 1.8-2h13a2 2 0 0 1 1.8 2v2.2H3.8z" fill="#3d8eea" />
          <path d="M8 3.6v3.4M16 3.6v3.4" stroke="#1d5cb4" strokeWidth="1.8" strokeLinecap="round" />
          <rect x="8" y="12.4" width="3" height="2.6" rx="0.6" fill="#f05a67" />
          <rect x="13" y="12.4" width="3" height="2.6" rx="0.6" fill="#9cc8f5" />
        </svg>
      );
    case 'send':
      return (
        <svg {...common}>
          <path d="M3.2 11.2L21 3.6l-7.2 17.2-3.2-7.4z" fill="#8fd4ff" stroke="#1c56a8" strokeWidth="1.2" strokeLinejoin="round" />
          <path d="M10.6 13.4L21 3.6" fill="none" stroke="#1c56a8" strokeWidth="1.3" strokeLinecap="round" />
        </svg>
      );
    case 'key':
      return (
        <svg {...common}>
          <circle cx="7.8" cy="12" r="4.4" fill="#ffe9a8" stroke="#a56a0b" strokeWidth="1.2" />
          <circle cx="7.8" cy="12" r="1.5" fill="#fffdf4" stroke="#a56a0b" strokeWidth="0.9" />
          <path d="M12 12h9v3.4M17.8 12v2.6" fill="none" stroke="#a56a0b" strokeWidth="1.9" strokeLinecap="round" />
        </svg>
      );
    case 'chat':
      return (
        <svg {...common}>
          <path
            d="M3.4 9.6c0-2.9 2.8-5.2 6.2-5.2s6.2 2.3 6.2 5.2-2.8 5.2-6.2 5.2c-.6 0-1.2-.1-1.7-.2L4.7 16l.8-2.3a4.9 4.9 0 0 1-2.1-4.1z"
            fill="#eaf6ff"
            stroke="#2b6fbf"
            strokeWidth="1.2"
            strokeLinejoin="round"
          />
          <path
            d="M9.4 15.4c.8 2 2.9 3.4 5.6 3.4.5 0 1.1-.1 1.6-.2l2.8 1.5-.6-2a4.2 4.2 0 0 0 1.8-3.5c0-1.4-.7-2.6-1.8-3.4"
            fill="#d5eeff"
            stroke="#2b6fbf"
            strokeWidth="1.2"
            strokeLinejoin="round"
          />
          <circle cx="7.2" cy="9.4" r="0.8" fill="#2b6fbf" />
          <circle cx="10.2" cy="9.4" r="0.8" fill="#2b6fbf" />
        </svg>
      );
    case 'file':
      return (
        <svg {...common}>
          <path
            d="M6 2.8h7.3L18 7.5v13.7H6z"
            fill="#f4f9ff"
            stroke="#2b6fbf"
            strokeWidth="1.2"
            strokeLinejoin="round"
          />
          <path d="M13.3 2.8v4.7H18" fill="#dcecff" stroke="#2b6fbf" strokeWidth="1.1" strokeLinejoin="round" />
          <path
            d="M8.6 11.4h6.8M8.6 14.2h6.8M8.6 17h4.4"
            fill="none"
            stroke="#4b86c7"
            strokeWidth="1.15"
            strokeLinecap="round"
          />
        </svg>
      );
    default:
      return (
        <svg {...common}>
          <circle cx="12" cy="12" r="4" fill="currentColor" />
        </svg>
      );
  }
}

interface EmblemPropsInternal {
  size?: number;
  className?: string;
}

/** Tiny glossy "小蓝" emblem used on titlebars and sidebar headers. */
export function EmblemIcon({ size = 20, className }: EmblemPropsInternal) {
  const id = useId().replace(/:/g, '');
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" className={className ? `qq-emblem ${className}` : 'qq-emblem'} aria-hidden="true" focusable="false">
      <defs>
        <linearGradient id={`emb-body-${id}`} x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#9fe1ff" />
          <stop offset="0.55" stopColor="#3b95f0" />
          <stop offset="1" stopColor="#1b5cc0" />
        </linearGradient>
        <linearGradient id={`emb-visor-${id}`} x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#1e4483" />
          <stop offset="1" stopColor="#0c234d" />
        </linearGradient>
      </defs>
      <circle cx="12" cy="12" r="10.6" fill="url(#emb-body)" stroke="#12438f" strokeWidth="1.3" />
      <circle cx="12" cy="12" r="8.8" fill="none" stroke="#d6f2ff" strokeWidth="0.9" opacity="0.65" />
      <rect x="6" y="8.4" width="12" height="7.2" rx="3.6" fill={`url(#emb-visor-${id})`} stroke="#66c4ff" strokeWidth="0.7" />
      <path d="M9.2 10.6l1.5 1.3-1.5 1.4M13.6 12.1h2.4" fill="none" stroke="#7ce7ff" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" />
      <ellipse cx="8.4" cy="6.6" rx="3" ry="1.2" fill="#ffffff" opacity="0.5" transform="rotate(-24 8.4 6.6)" />
    </svg>
  );
}

export interface MascotPropsInternal {
  size?: number;
  mood?: BuddyMood;
  className?: string;
}

/**
 * 「待办小蓝」 — original fuzzy sky-blue companion robot with dark visor,
 * `>—` cyan eyes, pastel sparkles. Used in the Buddy panel and empty states.
 */
export function Mascot({ size = 150, mood = 'happy', className }: MascotPropsInternal) {
  const id = useId().replace(/:/g, '');
  const eyeMood = mood === 'sleepy' ? 'sleepy' : mood === 'working' ? 'working' : 'happy';
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 200 200"
      className={className ? `qq-mascot ${className}` : 'qq-mascot'}
      role="img"
      aria-label="待办小蓝"
    >
      <defs>
        <radialGradient id={`m-fuzz-${id}`} cx="42%" cy="30%" r="80%">
          <stop offset="0" stopColor="#9be3ff" />
          <stop offset="0.42" stopColor="#58adf7" />
          <stop offset="0.82" stopColor="#2f7de6" />
          <stop offset="1" stopColor="#1e5bc2" />
        </radialGradient>
        <radialGradient id={`m-belly-${id}`} cx="45%" cy="25%" r="85%">
          <stop offset="0" stopColor="#b9edff" />
          <stop offset="0.55" stopColor="#5aaef7" />
          <stop offset="1" stopColor="#2a72dc" />
        </radialGradient>
        <linearGradient id={`m-visor-${id}`} x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#214a8d" />
          <stop offset="0.5" stopColor="#12306a" />
          <stop offset="1" stopColor="#0a1e47" />
        </linearGradient>
        <linearGradient id={`m-fuzz-edge-${id}`} x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#3f8ff0" />
          <stop offset="1" stopColor="#194fa8" />
        </linearGradient>
      </defs>

      {/* soft ground shadow */}
      <ellipse cx="100" cy="176" rx="52" ry="10" fill="#3f7bc4" opacity="0.22" />

      {/* sparkles */}
      <g fill="#fff3b8" opacity="0.95">
        <path d="M32 54l3.2 7.4 7.4 3.2-7.4 3.2-3.2 7.4-3.2-7.4-7.4-3.2 7.4-3.2z" opacity="0.85" />
        <path d="M168 40l2.5 5.8 5.8 2.5-5.8 2.5-2.5 5.8-2.5-5.8-5.8-2.5 5.8-2.5z" opacity="0.75" />
        <circle cx="174" cy="104" r="3.2" opacity="0.8" />
        <circle cx="24" cy="104" r="2.4" opacity="0.7" />
        <circle cx="156" cy="150" r="2.8" fill="#ffffff" opacity="0.8" />
        <circle cx="42" cy="140" r="2" fill="#ffffff" opacity="0.7" />
      </g>

      {/* legs */}
      <rect x="76" y="146" width="18" height="27" rx="9" fill={`url(#m-belly-${id})`} stroke="#174c9c" strokeWidth="2" />
      <rect x="106" y="146" width="18" height="27" rx="9" fill={`url(#m-belly-${id})`} stroke="#174c9c" strokeWidth="2" />
      <path d="M76 165h18M106 165h18" stroke="#164a98" strokeWidth="2.4" strokeLinecap="round" opacity="0.65" />

      {/* arms */}
      <rect x="42" y="106" width="20" height="30" rx="10" fill={`url(#m-belly-${id})`} stroke="#174c9c" strokeWidth="2" transform="rotate(24 52 121)" />
      <rect x="138" y="106" width="20" height="30" rx="10" fill={`url(#m-belly-${id})`} stroke="#174c9c" strokeWidth="2" transform="rotate(-24 148 121)" />

      {/* fuzzy head silhouette (scalloped bumps behind the main sphere) */}
      <g fill={`url(#m-fuzz-edge-${id})`} stroke="#174c9c" strokeWidth="2">
        <circle cx="100" cy="42" r="19" />
        <circle cx="132" cy="49" r="19" />
        <circle cx="157" cy="72" r="19" />
        <circle cx="165" cy="102" r="19" />
        <circle cx="152" cy="130" r="18" />
        <circle cx="126" cy="146" r="17" />
        <circle cx="74" cy="146" r="17" />
        <circle cx="48" cy="130" r="18" />
        <circle cx="35" cy="102" r="19" />
        <circle cx="43" cy="72" r="19" />
        <circle cx="68" cy="49" r="19" />
      </g>
      {/* main head sphere covering inner strokes */}
      <circle cx="100" cy="98" r="64" fill={`url(#m-fuzz-${id})`} />
      {/* glossy highlight */}
      <path d="M54 78c8-24 28-39 52-41 8 0 14 3 13 8-2 6-13 6-25 10-17 6-27 16-33 28-3 6-8 2-7-5z" fill="#ffffff" opacity="0.34" />
      <circle cx="148" cy="88" r="5" fill="#ffffff" opacity="0.22" />

      {/* visor */}
      <rect x="52" y="68" width="96" height="56" rx="27" fill={`url(#m-visor-${id})`} stroke="#0c2a5e" strokeWidth="2.5" />
      <rect x="56" y="72" width="88" height="48" rx="23" fill="none" stroke="#61c1ff" strokeWidth="1.4" opacity="0.55" />
      <path d="M64 82c14-7 34-9 48-8" fill="none" stroke="#7fd2ff" strokeWidth="2" strokeLinecap="round" opacity="0.35" />

      {/* eyes: classic `>—` expression */}
      {eyeMood === 'happy' && (
        <g fill="none" stroke="#7ce7ff" strokeWidth="5" strokeLinecap="round" strokeLinejoin="round">
          <path d="M82 86l13 10-13 10" />
          <path d="M108 96h18" />
        </g>
      )}
      {eyeMood === 'working' && (
        <g fill="none" stroke="#7ce7ff" strokeWidth="5" strokeLinecap="round" strokeLinejoin="round">
          <path d="M84 86l13 10-13 10" />
          <path d="M116 86l-13 10 13 10" />
        </g>
      )}
      {eyeMood === 'sleepy' && (
        <g fill="none" stroke="#7ce7ff" strokeWidth="5" strokeLinecap="round">
          <path d="M82 97h13" />
          <path d="M108 97h16" />
        </g>
      )}
      {/* cheek blush accents */}
      <circle cx="66" cy="112" r="4.5" fill="#ff9fb4" opacity="0.5" />
      <circle cx="134" cy="112" r="4.5" fill="#ff9fb4" opacity="0.5" />

      {/* belly with `>_` chest mark */}
      <rect x="74" y="126" width="52" height="32" rx="16" fill={`url(#m-belly-${id})`} stroke="#174c9c" strokeWidth="2" />
      <path d="M90 138l6 4.5-6 4.5M103 147h11" fill="none" stroke="#a9efff" strokeWidth="3" strokeLinecap="round" strokeLinejoin="round" />
      <path d="M82 131c6-2 16-3 24-2" fill="none" stroke="#ffffff" strokeWidth="1.6" strokeLinecap="round" opacity="0.45" />
    </svg>
  );
}
