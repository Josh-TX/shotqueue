<template>
  <Modal :title="`Update Position of ${preset.name}`" @close="$emit('close')">
    <p class="help-text">Use an external PTZ controller to move {{ cameraLabel }} to the desired position.</p>
    <FocusThumbnail v-model:point="focusPoint" :camera="camera" @focused="(pos) => (focusedAt = pos)" />

    <p v-if="!canCapture" class="error-text">Camera is currently moving. Wait for it to settle before updating.</p>

    <p v-if="error" class="error-text">{{ error }}</p>

    <div class="modal-actions">
      <button @click="$emit('close')">Cancel</button>
      <button class="primary" :disabled="!canCapture || saving" @click="submit">Update Position</button>
    </div>
  </Modal>
</template>

<script setup>
import { computed, onMounted, onUnmounted, ref } from 'vue';
import Modal from './Modal.vue';
import FocusThumbnail from './FocusThumbnail.vue';
import { api } from '../api.js';
import { cameraName } from '../store.js';

const props = defineProps({ camera: Object, preset: Object });
const emit = defineEmits(['close']);

const cameraLabel = computed(() => cameraName(props.camera));
const error = ref('');
const focusPoint = ref(props.preset.focusPoint ?? null);
const focusedAt = ref(null);
const saving = ref(false);

const canCapture = computed(() => !props.camera.triggeringPresetId);

onMounted(() => {
  document.addEventListener('keydown', onKeydown);
});
onUnmounted(() => {
  document.removeEventListener('keydown', onKeydown);
});

function onKeydown(e) {
  if (e.key !== 'Enter' || e.isComposing || e.target.closest?.('button')) return;
  if (!canCapture.value) return;
  e.preventDefault();
  submit();
}

async function submit() {
  if (saving.value) return; // a save can take a moment while the lens settles
  saving.value = true;
  const focus = { focusPoint: focusPoint.value, focusedAt: focusedAt.value };
  try {
    await api.updatePresetPosition(props.camera.cameraNum, props.preset.id, focus);
    emit('close');
  } catch (e) {
    error.value = e.message;
    saving.value = false;
  }
}
</script>
