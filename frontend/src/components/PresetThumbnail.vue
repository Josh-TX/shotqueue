<template>
  <div
    class="preset-thumb"
    :class="[borderClass, { dragging, 'hover-queue': isLive, 'no-hover': isActive || isTriggering }]"
    draggable="true"
    @click="onClick"
    @dragstart="$emit('drag-start', $event)"
    @dragenter="$emit('drag-enter')"
    @dragover.prevent="$event.dataTransfer.dropEffect = 'move'"
    @dragend="$emit('drag-end')"
    @contextmenu.prevent.stop="openMenu"
  >
    <img v-if="preset.thumbnailVersion != null && !imgError" :src="imgSrc" :alt="preset.name" draggable="false" @error="imgError = true" />
    <div v-else class="preset-thumb-placeholder">No thumbnail</div>
    <div class="preset-thumb-gradient" />
    <span v-if="focusPoint" class="focus-point-mark" :style="{ left: focusPoint.x + '%', top: focusPoint.y + '%' }">&times;</span>
    <div class="preset-thumb-name">{{ preset.name }}</div>
    <span v-if="preset.hasFocus" class="focus-lock-badge" title="Has a stored focus">F</span>
    <div v-if="selectedGroupMembers.length" class="group-swatches">
      <span v-for="g in selectedGroupMembers" :key="g.id" class="group-swatch" :style="{ background: groupColor(g, g.index) }" />
    </div>
    <!-- temporary debug indicator for wasTaken, remove once the auto-queue logic is verified -->
    <svg v-if="preset.wasTaken" class="preset-thumb-debug" title="wasTaken" viewBox="0 0 10 10"><circle cx="5" cy="5" r="5" /></svg>
  </div>

  <ContextMenu v-if="menu" :x="menu.x" :y="menu.y" :items="menuItems" :title="preset.name" @close="menu = null" />

  <UpdatePresetModal
    v-if="updatingPosition"
    :camera="camera"
    :preset="preset"
    @close="updatingPosition = false"
  />

  <PromptModal
    v-if="renaming"
    :title="`Rename ${preset.name}`"
    label="New Preset Name"
    :initial-value="preset.name"
    submit-label="Rename"
    :on-submit="doRename"
    @close="renaming = false"
  />

  <ConfirmDialog
    v-if="deleting"
    title="Delete Preset"
    :message="`Delete preset &quot;${preset.name}&quot;?`"
    @confirm="doDelete"
    @cancel="deleting = false"
  />
</template>

<script setup>
import { computed, ref, watch } from 'vue';
import { api } from '../api.js';
import { groupColor } from '../colors.js';
import ContextMenu from './ContextMenu.vue';
import PromptModal from './PromptModal.vue';
import ConfirmDialog from './ConfirmDialog.vue';
import UpdatePresetModal from './UpdatePresetModal.vue';

const props = defineProps({ camera: Object, preset: Object, dragging: Boolean });
defineEmits(['drag-start', 'drag-enter', 'drag-end']);

const isActive = computed(() => props.camera.activePresetId === props.preset.id);
const isLive = computed(() => props.camera.status === 'live');
const isTriggering = computed(() => props.camera.triggeringPresetId === props.preset.id);
const isQueued = computed(() => props.camera.queued?.presetId === props.preset.id);

const borderClass = computed(() => {
  if (isActive.value && isLive.value) return 'border-active-live';
  if (isActive.value) return 'border-active';
  if (isTriggering.value) return 'border-triggering';
  if (isQueued.value) return 'border-queued';
  const { activePresetId, triggeringPresetId, lastActivePresetId } = props.camera;
  if (!activePresetId && !triggeringPresetId && lastActivePresetId === props.preset.id) return isLive.value ? 'border-last-active-live' : 'border-last-active';
  return '';
});

const selectedGroupMembers = computed(() =>
  props.camera.groups
    .map((g, index) => ({ ...g, index }))
    .filter((g) => (g.id === props.camera.selectedGroupId || props.camera.selectedGroupIds?.includes(g.id)) && g.members.includes(props.preset.id)),
);

const imgSrc = computed(() => `/api/presets/${props.preset.id}/thumbnail?v=${props.preset.thumbnailVersion}`);
const imgError = ref(false);
watch(() => props.preset.thumbnailVersion, () => (imgError.value = false));

let triggerPending = false;
function trigger() {
  if (triggerPending) return;
  triggerPending = true;
  api.triggerPreset(props.camera.cameraNum, props.preset.id)
    .catch((e) => alert(e.message))
    .finally(() => (triggerPending = false));
}
function queue() {
  api.queuePreset(props.camera.cameraNum, props.preset.id).catch((e) => alert(e.message));
}
function unqueue() {
  api.unqueue(props.camera.cameraNum).catch((e) => alert(e.message));
}
function toggleQueue() {
  if (isActive.value || isTriggering.value) return;
  isQueued.value ? unqueue() : queue();
}

function onClick(e) {
  if (e.ctrlKey || e.shiftKey || e.altKey || e.metaKey) {
    toggleQueue();
    return;
  }
  if (isActive.value || isTriggering.value) return;
  if (!isLive.value) {
    trigger();
  } else if (!isQueued.value) {
    queue();
  } else {
    unqueue();
  }
}

const menu = ref(null);
function openMenu(e) {
  menu.value = { x: e.clientX, y: e.clientY };
}
function oneTouchFocus() {
  api.oneTouchFocus(props.camera.cameraNum, props.preset.id).catch((e) => alert(e.message));
}
function forgetFocus() {
  api.forgetFocus(props.camera.cameraNum, props.preset.id).catch((e) => alert(e.message));
}
const focusPoint = computed(() =>
  props.camera.supportsFocus !== false && !props.camera.autoFocus ? props.preset.focusPoint : null,
);
const canOneTouch = computed(() => isActive.value && props.camera.supportsFocus !== false && !props.camera.autoFocus);
const menuItems = computed(() => [
  ...(canOneTouch.value ? [{ label: 'One-Touch Focus', action: oneTouchFocus }] : []),
  ...(props.preset.hasFocus ? [{ label: 'Forget Focus', action: forgetFocus }] : []),
  ...(isActive.value
    ? []
    : [
        {
          label: isQueued.value ? 'Unqueue Preset' : 'Queue Preset',
          disabled: isTriggering.value,
          action: toggleQueue,
        },
      ]),
  { divider: true },
  ...props.camera.groups.map((g, i) => ({
    checkbox: true,
    label: g.name,
    color: groupColor(g, i),
    checked: g.members.includes(props.preset.id),
    onToggle: (checked) => toggleGroup(g, checked),
  })),
  ...(props.camera.groups.length ? [{ divider: true }] : []),
  { label: 'Update Position', action: () => (updatingPosition.value = true) },
  { label: 'Rename Preset', action: () => (renaming.value = true) },
  { label: 'Delete Preset', action: () => (deleting.value = true) },
]);

const updatingPosition = ref(false);

function toggleGroup(g, checked) {
  api.setMember(props.camera.cameraNum, g.id, props.preset.id, { inGroup: checked }).catch((e) => alert(e.message));
}

const renaming = ref(false);
async function doRename(name) {
  await api.renamePreset(props.camera.cameraNum, props.preset.id, name);
}

const deleting = ref(false);
async function doDelete() {
  await api.deletePreset(props.camera.cameraNum, props.preset.id);
  deleting.value = false;
}
</script>
