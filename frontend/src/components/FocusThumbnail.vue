<template>
  <p v-if="positional" class="focus-point-note">click the thumbnail to reposition the focus point</p>
  <p v-else class="refresh-thumb-note">thumbnail refreshed every 500ms</p>
  <div class="focus-thumb" :class="{ positional }">
    <img
      class="large-thumb"
      :src="thumbnailUrl"
      alt="current position"
      draggable="false"
      @pointerdown="onPointerDown"
      @pointermove="onPointerMove"
      @pointerup="onPointerUp"
      @pointercancel="dragPoint = null"
    />
    <div v-if="positional" class="focus-marker" :style="{ left: shownPoint.x + '%', top: shownPoint.y + '%' }">
      <span class="focus-corner tl" /><span class="focus-corner tr" />
      <span class="focus-corner bl" /><span class="focus-corner br" />
      &times;
    </div>
  </div>

  <div v-if="supportsFocus" class="focus-mode">
    <span class="focus-mode-label">Focus Mode</span>
    <label><input type="radio" :checked="!positional" @change="setPositional(false)" /> generic</label>
    <label><input type="radio" :checked="positional" @change="setPositional(true)" /> positional</label>
    <span v-if="camera.autoFocus" class="focus-mode-auto">can't one-touch focus because camera is in auto-focus mode</span>
    <button v-else type="button" :disabled="status !== 'idle' || moving" @click="focus">
      {{ { idle: 'Re-focus now', focusing: 'focusing...', focused: 'focused!' }[status] }}
    </button>
  </div>
  <p v-if="error" class="error-text">{{ error }}</p>
  <hr v-if="supportsFocus" class="focus-divider" />
</template>

<script setup>
import { computed, onMounted, onUnmounted, ref } from 'vue';
import { api } from '../api.js';

const FEEDBACK_MS = 750;

const props = defineProps({
  camera: Object,
  // null = generic focus mode, otherwise { x, y } in percent from the left and top edges
  point: { type: Object, default: null },
});
// focused: the camera position at the last successful focus, or null if it failed
const emit = defineEmits(['update:point', 'focused']);

const supportsFocus = computed(() => props.camera.supportsFocus !== false);
const positional = computed(() => supportsFocus.value && !!props.point);
const moving = computed(() => !!props.camera.triggeringPresetId);
const status = ref('idle');
const error = ref('');
// remembered so that toggling to generic and back keeps the chosen point
let lastPoint = props.point ?? { x: 50, y: 50 };

// follows the pointer while it's held down; becomes the focus point on release
const dragPoint = ref(null);
const shownPoint = computed(() => dragPoint.value ?? props.point);

const refreshTs = ref(Date.now());
const thumbnailUrl = computed(() => `/api/cameras/${props.camera.cameraNum}/snapshot?t=${refreshTs.value}`);

let interval;
let timeout;
onMounted(() => (interval = setInterval(() => (refreshTs.value = Date.now()), 500)));
onUnmounted(() => {
  clearInterval(interval);
  clearTimeout(timeout);
});

const delay = () => new Promise((resolve) => (timeout = setTimeout(resolve, FEEDBACK_MS)));

function setPositional(on) {
  emit('update:point', on ? lastPoint : null);
}

function pointAt(e) {
  const rect = e.target.getBoundingClientRect();
  const percent = (offset, size) => Math.min(100, Math.max(0, Math.round((offset / size) * 100)));
  return { x: percent(e.clientX - rect.left, rect.width), y: percent(e.clientY - rect.top, rect.height) };
}

function onPointerDown(e) {
  if (e.button !== 0 || !positional.value || status.value === 'focusing') return;
  // keeps move/release events coming when the pointer leaves the thumbnail
  e.target.setPointerCapture(e.pointerId);
  dragPoint.value = pointAt(e);
}

function onPointerMove(e) {
  if (dragPoint.value) dragPoint.value = pointAt(e);
}

function onPointerUp(e) {
  if (!dragPoint.value) return;
  dragPoint.value = null;
  if (!positional.value) return;
  lastPoint = pointAt(e);
  emit('update:point', lastPoint);
  if (!props.camera.autoFocus && !moving.value) focus(lastPoint);
}

// the button passes its click event, so only a thumbnail release supplies a point of its own
async function focus(arg) {
  const point = arg instanceof Event ? props.point : arg;
  clearTimeout(timeout);
  status.value = 'focusing';
  error.value = '';
  const minimum = delay();
  try {
    const { position } = await api.focusNow(props.camera.cameraNum, point);
    emit('focused', position);
    await minimum;
    status.value = 'focused';
    await delay();
  } catch (e) {
    emit('focused', null);
    error.value = e.message;
  }
  status.value = 'idle';
}
</script>
