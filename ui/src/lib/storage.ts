// localStorage that never throws. Reads and writes fail when storage is full, disabled by policy, or (older
// Safari) in a private window, and touching `localStorage` itself throws when it's blocked entirely. A
// preference that can't be saved isn't worth breaking the toggle that saves it.
export const store = {
  get(key: string): string | null {
    try { return localStorage.getItem(key); } catch { return null; }
  },
  set(key: string, value: string) {
    try { localStorage.setItem(key, value); } catch { /* not saved; the in-memory value still applies */ }
  },
  remove(key: string) {
    try { localStorage.removeItem(key); } catch { /* ignore */ }
  },
};
