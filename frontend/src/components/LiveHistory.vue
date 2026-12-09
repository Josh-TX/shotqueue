<template>
  <TransitionGroup tag="div" name="lh" class="live-history">
    <div v-for="item in items" :key="item.key" class="lh-item" :class="item.cls">
      <template v-if="item.kind === 'chev'">
        <svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><polyline points="9 6 15 12 9 18" /></svg>
      </template>
      <template v-else-if="item.kind === 'empty'">
        <span class="lh-name">—</span>
      </template>
      <template v-else>
        <span class="lh-name">Cam {{ item.num }}</span>
        <span class="lh-time">{{ fmt(item) }}</span>
      </template>
    </div>
  </TransitionGroup>
</template>

<script setup>
import { computed, onBeforeUnmount, ref } from 'vue';
import { liveHistory } from '../liveHistory.js';

const now = ref(Date.now());
const timer = setInterval(() => (now.value = Date.now()), 100);
onBeforeUnmount(() => clearInterval(timer));

// One flat list so an entry keeps its element when it moves from the current slot to the previous
// slot; TransitionGroup then animates it across the chevron.
const items = computed(() => {
  const out = [];
  const prev = liveHistory.previous;
  if (prev) {
    out.push({ key: 'e' + prev.id, kind: 'cam', cls: 'prev', ...prev });
    out.push({ key: 'chev', kind: 'chev', cls: 'chev' });
  }
  const cur = liveHistory.current.slice(0, 2);
  if (!cur.length) out.push({ key: 'empty', kind: 'empty', cls: 'live' });
  for (const e of cur) out.push({ key: 'e' + e.id, kind: 'cam', cls: 'live', ...e });
  return out;
});

function fmt(e) {
  const ms = Math.max(0, (e.endedAt ?? now.value) - e.since);
  return (ms / 1000).toFixed(1) + 's';
}
</script>
