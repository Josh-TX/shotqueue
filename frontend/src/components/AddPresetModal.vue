<template>
  <Modal title="Add Preset" @close="$emit('close')">
    <p class="help-text">Use an external PTZ controller to move {{ cameraLabel }} to the desired position.</p>
    <FocusThumbnail v-model:point="focusPoint" :camera="camera" @focused="(pos) => (focusedAt = pos)" />

    <p v-if="!canCapture" class="error-text">Camera is currently moving. Wait for it to settle before adding a preset.</p>

    <div class="field">
      <label>Preset name</label>
      <input ref="nameEl" type="text" v-model="name" />
    </div>

    <div class="field" v-if="camera.groups.length">
      <label>Add to groups</label>
      <div class="add-preset-group-checks">
        <input
          v-for="(g, i) in camera.groups"
          :key="g.id"
          type="checkbox"
          class="g-checkbox"
          :style="{ '--group-color': groupColor(g, i) }"
          :title="g.name"
          :value="g.id"
          v-model="groupIds"
        />
      </div>
    </div>

    <p v-if="error" class="error-text">{{ error }}</p>

    <div class="modal-actions">
      <button @click="$emit('close')">Cancel</button>
      <button class="primary" :disabled="!name.trim() || !canCapture || saving" @click="submit">Add Preset</button>
    </div>
  </Modal>
</template>

<script setup>
import { computed, onMounted, onUnmounted, ref } from 'vue';
import Modal from './Modal.vue';
import FocusThumbnail from './FocusThumbnail.vue';
import { api } from '../api.js';
import { cameraName } from '../store.js';
import { groupColor } from '../colors.js';

const props = defineProps({ camera: Object });
const emit = defineEmits(['close']);

const cameraLabel = computed(() => cameraName(props.camera));
const name = ref(`Preset ${props.camera.presets.length + 1}`);
const groupIds = ref([]);
const error = ref('');
const focusPoint = ref(null);
const focusedAt = ref(null);
const saving = ref(false);
const nameEl = ref(null);

const canCapture = computed(() => !props.camera.triggeringPresetId);

onMounted(() => {
  nameEl.value?.focus();
  nameEl.value?.select();
  document.addEventListener('keydown', onKeydown);
});
onUnmounted(() => {
  document.removeEventListener('keydown', onKeydown);
});

function onKeydown(e) {
  if (e.key !== 'Enter' || e.isComposing || e.target.closest?.('button')) return;
  if (!name.value.trim() || !canCapture.value) return;
  e.preventDefault();
  submit();
}

async function submit() {
  if (saving.value) return; // a save can take a moment while the lens settles
  saving.value = true;
  const focus = { focusPoint: focusPoint.value, focusedAt: focusedAt.value };
  try {
    await api.addPreset(props.camera.cameraNum, name.value.trim(), groupIds.value, focus);
    emit('close');
  } catch (e) {
    error.value = e.message;
    saving.value = false;
  }
}
</script>
