import { computed, reactive } from 'vue';
import { api } from './api.js';
import { updateLive } from './liveHistory.js';

export const store = reactive({
  cameras: [],
  scenes: [],
  wsConnected: false,
  atemConnected: false,
});

// store.cameras arrives sorted by cameraNum from the backend; sort again here so the columns and
// the visibility sidebar can't disagree.
export const sortedCameras = computed(() => [...store.cameras].sort((a, b) => a.cameraNum - b.cameraNum));
export const visibleCameras = computed(() => sortedCameras.value.filter((c) => !c.isHidden));

function findCamera(cameraNum) {
  return store.cameras.find((c) => c.cameraNum === cameraNum);
}

function mergeStructural(incoming) {
  store.cameras = incoming.map((cam) => {
    const existing = findCamera(cam.cameraNum);
    if (existing) {
      Object.assign(existing, cam);
      return existing;
    }
    return { ...cam };
  });
}

export async function loadInitial() {
  const cameras = await api.listCameras();
  store.cameras = cameras;
}

export function connectWebSocket() {
  const proto = location.protocol === 'https:' ? 'wss' : 'ws';
  const ws = new WebSocket(`${proto}://${location.host}/ws`);
  ws.onopen = () => (store.wsConnected = true);
  ws.onclose = () => {
    store.wsConnected = false;
    store.atemConnected = false;
    setTimeout(connectWebSocket, 1000);
  };
  ws.onmessage = (event) => {
    const msg = JSON.parse(event.data);
    if (msg.type === 'state') {
      mergeStructural(msg.cameras);
      store.scenes = msg.scenes ?? [];
      store.atemConnected = msg.atemConnected;
      updateLive(msg.liveSources);
    }
  };
  return ws;
}

export function activePresetOf(camera) {
  return camera.presets.find((p) => p.id === camera.activePresetId) ?? null;
}

export function cameraName(camera) {
  return `Camera ${camera.cameraNum}`;
}
