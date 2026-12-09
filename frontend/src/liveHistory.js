import { reactive } from 'vue';

// Short-lived, client-side history of ATEM program sources. `current` holds every source live
// right now (more than one during a fade), `previous` the most recent source that left.
export const liveHistory = reactive({ previous: null, current: [] });

let nextId = 1;

export function updateLive(sources, now = Date.now()) {
  const list = sources ?? [];
  const cur = liveHistory.current;
  const stay = cur.filter((e) => list.includes(e.num));
  const removed = cur.filter((e) => !list.includes(e.num));
  const added = list.filter((n) => !cur.some((e) => e.num === n)).map((num) => ({ id: nextId++, num, since: now, endedAt: null }));
  if (!removed.length && !added.length) return;
  if (removed.length) {
    const left = removed[removed.length - 1];
    left.endedAt = now;
    liveHistory.previous = left;
  }
  liveHistory.current = [...stay, ...added];
}
