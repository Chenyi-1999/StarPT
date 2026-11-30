<!--
From Uiverse.io by Bodyhc - https://uiverse.io/Bodyhc/red-lionfish-43
MIT License, Copyright (c) Bodyhc (Abdullah Soliman)

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in
all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
THE SOFTWARE.
-->
<template>
  <div class="automation-disclosure">
    <button
      class="automation-disclosure__button"
      type="button"
      :aria-label="title + (expanded ? ' 收起' : ' 展开')"
      :aria-expanded="expanded"
      :aria-controls="controls"
      @click="$emit('toggle')"
    >
      <strong>{{ title }}</strong>
      <span class="automation-disclosure__state" aria-hidden="true">
        <span class="automation-disclosure__track"></span>
        <span class="automation-disclosure__labels">
          <span class="automation-disclosure__label automation-disclosure__label--expand">
            展开
          </span>
          <span class="automation-disclosure__label automation-disclosure__label--collapse">
            收起
          </span>
        </span>
      </span>
    </button>
    <p v-if="!expanded" class="automation-disclosure__summary">{{ summary }}</p>
  </div>
</template>

<script setup lang="ts">
defineProps<{
  title: string
  summary: string
  expanded: boolean
  controls: string
}>()

defineEmits<{ toggle: [] }>()
</script>

<style scoped>
.automation-disclosure {
  flex: 1 1 auto;
  min-width: 0;
}

.automation-disclosure__button {
  display: inline-flex;
  min-height: 28px;
  align-items: center;
  gap: 8px;
  padding: 0;
  border: 0;
  border-radius: 4px;
  background: transparent;
  color: var(--el-text-color-primary);
  cursor: pointer;
  font: inherit;
  text-align: left;
  user-select: none;
}

.automation-disclosure__button:focus-visible {
  outline: 2px solid var(--el-color-primary);
  outline-offset: 3px;
}

.automation-disclosure__summary {
  margin: 2px 0 0;
  color: var(--star-muted, var(--el-text-color-secondary));
  font-size: 0.8125rem;
  line-height: 1.4;
  overflow-wrap: anywhere;
}

.automation-disclosure__state {
  display: inline-flex;
  flex: 0 0 auto;
  align-items: center;
  gap: 5px;
  color: var(--star-muted, var(--el-text-color-secondary));
  font-size: 0.75rem;
  line-height: 15px;
}

.automation-disclosure__track {
  position: relative;
  width: 25px;
  height: 15px;
  border-radius: 999px;
  background: #05012c;
  box-shadow: inset 0 0 0 1px var(--el-border-color);
  transition: background-color 125ms ease-out;
}

.automation-disclosure__track::after {
  position: absolute;
  top: 1px;
  left: 1px;
  width: 13px;
  height: 13px;
  border-radius: 50%;
  background: #fff;
  box-shadow: 0 2px 2px rgb(37 34 71 / 10%);
  content: '';
  transition: transform 125ms ease-out;
}

.automation-disclosure__labels {
  position: relative;
  width: 2em;
  height: 15px;
  overflow: hidden;
  font-weight: 700;
  white-space: nowrap;
}

.automation-disclosure__label {
  position: absolute;
  inset: 0 auto auto 0;
  transition:
    transform 125ms ease-out,
    opacity 125ms ease-out;
}

.automation-disclosure__label--collapse {
  opacity: 0;
  transform: translateY(100%);
}

.automation-disclosure__button[aria-expanded='true'] .automation-disclosure__track {
  background: #ffb500;
  box-shadow: none;
}

.automation-disclosure__button[aria-expanded='true'] .automation-disclosure__track::after {
  transform: translateX(10px);
}

.automation-disclosure__button[aria-expanded='true'] .automation-disclosure__label--expand {
  opacity: 0;
  transform: translateY(-100%);
}

.automation-disclosure__button[aria-expanded='true'] .automation-disclosure__label--collapse {
  opacity: 1;
  transform: translateY(0);
}

@media (prefers-reduced-motion: reduce) {
  .automation-disclosure__track,
  .automation-disclosure__track::after,
  .automation-disclosure__label {
    transition: none;
  }
}
</style>
