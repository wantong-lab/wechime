import { afterEach, describe, expect, it, vi } from 'vitest';
import { callWindowCommand, setWindowDragger, startWindowDragging } from './windowCommands';

afterEach(() => {
  setWindowDragger(null);
});

describe('startWindowDragging', () => {
  it('is a safe no-op outside Tauri', async () => {
    await expect(startWindowDragging()).resolves.toBe(false);
  });

  it('supports overriding the window dragger for tests/preview', async () => {
    const fake = vi.fn().mockResolvedValue(true);
    setWindowDragger(fake);
    await expect(startWindowDragging()).resolves.toBe(true);
    expect(fake).toHaveBeenCalledTimes(1);

    setWindowDragger(null);
    await expect(startWindowDragging()).resolves.toBe(false);
  });

  it('never throws when the underlying dragger rejects', async () => {
    const fake = vi.fn().mockRejectedValue(new Error('boom'));
    setWindowDragger(fake);
    await expect(startWindowDragging()).resolves.toBe(false);
  });
});

describe('callWindowCommand', () => {
  it('is a safe no-op outside Tauri', async () => {
    await expect(callWindowCommand('window_show')).resolves.toBe(false);
  });
});
