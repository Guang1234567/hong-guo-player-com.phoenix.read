# `useScopeEvent` 组件事件约定

播放页前端组件事件统一按本套路写：用 `useScopeEvent` 包住组件原生 `emit`，对外仍是标准原生 emit，对内额外提供作用域内 `on/off` 订阅，订阅随组件卸载自动解绑。

## 公共 hook（`frontend/src/composables/useScopeEvent.ts`）

通用层，不绑定任何业务事件；事件表由使用方组件定义后喂给泛型。

```ts
import { onScopeDispose, type EmitFn } from 'vue'

export function useScopeEvent<E extends object>(rawEmit?: EmitFn<E>) {
  const listeners = new Map<keyof E, Set<(...args: any[]) => void>>()

  function on<K extends keyof E>(evt: K, fn: (...args: E[K] extends any[] ? E[K] : any[]) => void) {
    if (!listeners.has(evt)) listeners.set(evt, new Set())
    const set = listeners.get(evt)!
    set.add(fn as any)
    onScopeDispose(() => set.delete(fn as any)) // scope 卸载自动退订
  }

  function off<K extends keyof E>(evt: K, fn: (...args: any[]) => void) {
    listeners.get(evt)?.delete(fn as any)
  }

  function emitImpl(evt: keyof E, ...args: any[]) {
    rawEmit?.(evt as any, ...args)                   // 向上走原生 emit
    listeners.get(evt)?.forEach((fn) => fn(...args)) // 内部订阅者
  }

  return { on, off, emit: emitImpl as EmitFn<E> }
}
```

## 标准套路

### 子组件（事件表在这里定义，`defineEmits` 留在组件顶层）

```vue
<script setup lang="ts">
import { useScopeEvent } from '@/composables/useScopeEvent'

type PanelEvents = {
  'episode:pick': [ep: Episode]
}

// ① 组件顶层先声明 emits（独立成语句），再把 rawEmit 交进 hook
const rawEmit = defineEmits<PanelEvents>()
const ev = useScopeEvent<PanelEvents>(rawEmit)

// ② 组件内部也能订阅自己的事件（原生 emit 做不到），回调参数自动推断为 Episode
ev.on('episode:pick', (ep) => {
  // 内部联动
})

function onClick(ep: Episode) {
  ev.emit('episode:pick', ep) // 向上抛 + 通知内部订阅者
}
</script>

<template>
  <button v-for="ep in list" :key="ep.id" @click="onClick(ep)">
    {{ ep.number }}
  </button>
</template>
```

### 宿主（标准原生 emit 监听，不持有 ev）

```vue
<template>
  <EpisodePanel @episode:pick="selectEpisode" />
</template>

<script setup lang="ts">
function selectEpisode(ep: Episode) {
  resumeSeconds.value = 0
  // 选集后续逻辑
}
</script>
```

## 与原生 emit 对照

| 环节 | 原生 emit | `useScopeEvent` |
|---|---|---|
| 声明 emits | `defineEmits<PanelEvents>()` | 同左，结果直接传入 hook |
| 触发 | `emit('episode:pick', ep)` | `ev.emit('episode:pick', ep)`，先经原生 `rawEmit` 向上抛 |
| 内部订阅自己的事件 | ❌ 不支持 | ✅ `ev.on('episode:pick', (ep) => {})` |
| 卸载解绑 | 不需要 | `onScopeDispose` 自动退订，不用手写 `onUnmounted` |
| 宿主模板 | `@episode:pick="selectEpisode"` | 完全相同 |
| 类型校验 | 事件名 / 载荷编译期校验 | 同样校验，`on` 回调参数自动推断 |

## 规则边界

- **公共层不碰业务**：`useScopeEvent.ts` 不引入业务事件名、载荷类型或业务 import；业务事件表写在使用方组件里。
- **`ev` 只活在子组件内部**，不下传宿主；宿主只认标准的 `@事件名="handler"`。
- **不在宿主模板二次转发**：禁止 `@episode:pick="(ep) => ev.emit('episode:pick', ep)"` 这类写法——会重复触发，也反转子组件 hook。
- **`defineEmits` 不能下沉到 `.ts`，也不能内嵌成 hook 实参**：它是 `<script setup>` 编译期宏，只在当前 `.vue` 的顶层语句位置被编译器识别展开。必须先 `const rawEmit = defineEmits<PanelEvents>()` 独立成语句，再把 `rawEmit` 传进 hook；不要写成 `useScopeEvent<PanelEvents>(defineEmits<PanelEvents>())`——实参位置不会被宏转换，运行时抛 `ReferenceError: defineEmits is not defined`。
- **事件表用 `type` 别名**：`interface` 没有字符串索引签名，满足不了约束会报 constraint 错。
- **不传 `rawEmit` 时事件只走内部订阅**：宿主收不到；要向上抛就必须把 `defineEmits` 的结果传进去。
