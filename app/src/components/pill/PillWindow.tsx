import { useMemo } from 'react';
import { useAppStore } from '../../stores/appStore';
import { useThemeSlots } from '../../themes/ThemeContext';
import { computeStats } from '../../utils/tasks';

/** 148×42 glossy edge capsule: live pending badge + click to restore float / main. */
export function PillWindow() {
  const slots = useThemeSlots();
  const tasks = useAppStore((state) => state.tasks);
  const connected = useAppStore((state) => state.connected);
  const mode = useAppStore((state) => state.providerMode);
  const syncing = useAppStore((state) => state.syncing);
  const restoreFromPill = useAppStore((state) => state.restoreFromPill);
  const openMain = useAppStore((state) => state.openMain);
  const hidePill = useAppStore((state) => state.hidePill);

  const todoCount = useMemo(() => computeStats(tasks).todo, [tasks]);

  const handleOpenMain = async (): Promise<void> => {
    await openMain();
    await hidePill();
  };

  return (
    <div data-window="pill" className="qq-pill-page">
      <slots.Pill
        todoCount={todoCount}
        connected={connected}
        syncing={syncing}
        mode={mode}
        onRestore={() => void restoreFromPill()}
        onOpenMain={() => void handleOpenMain()}
      />
    </div>
  );
}
