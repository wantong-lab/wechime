import { useLayoutEffect, useRef, type HTMLAttributes, type ReactNode } from 'react';
import { usePresence } from './usePresence';

export interface CollapsibleProps extends Omit<HTMLAttributes<HTMLDivElement>, 'children'> {
  open: boolean;
  children: ReactNode;
  /** Exit duration in milliseconds (fallback unmount at `exitMs + 40`). */
  exitMs?: number;
}

/**
 * Height-collapsible wrapper driven by CSS Grid (`0fr -> 1fr`) + inner opacity.
 * Children unmount after the exit transition completes (or synchronously when
 * instant-exit is enabled), and the inner region becomes `inert` while closing
 * so keyboard focus can never land inside collapsing controls.
 */
export function Collapsible({ open, children, className, exitMs = 220, ...rest }: CollapsibleProps) {
  const presence = usePresence(open, { exitMs });
  const innerRef = useRef<HTMLDivElement | null>(null);

  useLayoutEffect(() => {
    const inner = innerRef.current;
    if (!inner) return;
    if (open) {
      inner.removeAttribute('inert');
    } else {
      inner.setAttribute('inert', '');
    }
  }, [open, presence.mounted]);

  const classes = ['qq-collapsible', className].filter(Boolean).join(' ');

  return (
    <div
      {...rest}
      className={classes}
      data-open={open ? 'true' : 'false'}
      data-phase={presence.phase}
    >
      {presence.mounted ? (
        <div
          ref={innerRef}
          className="qq-collapsible__inner"
          aria-hidden={!open}
          onTransitionEnd={presence.onTransitionEnd}
        >
          {children}
        </div>
      ) : null}
    </div>
  );
}

export default Collapsible;
