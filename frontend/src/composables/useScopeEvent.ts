import { onScopeDispose, type EmitFn } from 'vue'

/**
 * 作用域内事件 hook 的公共通用层，不绑定任何业务事件。
 * 事件表 E 由使用方定义（key=事件名，值=载荷元组）后喂给泛型：
 *
 * ```ts
 * type Events = { foo: [x: number] }
 * const rawEmit = defineEmits<Events>()
 * const ev = useScopeEvent<Events>(rawEmit)
 * ev.on('foo', (x) => {}) // x 推导为 number
 * ev.emit('foo', 1)
 * ```
 *
 * `emit` 与原生 emit 同型：事件名命中事件表、载荷按元组校验；
 * 订阅随当前组件 scope 自动注册 / 解绑，不用手写 onUnmounted 退订。
 * 传入 rawEmit 时，触发会同时走原生组件 emit。
 */
export function useScopeEvent<E extends object>(rawEmit?: EmitFn<E>) {
  const listeners = new Map<keyof E, Set<(...args: any[]) => void>>()

  function on<K extends keyof E>(evt: K, fn: (...args: E[K] extends any[] ? E[K] : any[]) => void) {
    if (!listeners.has(evt)) listeners.set(evt, new Set())
    const set = listeners.get(evt)!
    set.add(fn as any)
    onScopeDispose(() => set.delete(fn as any))
  }

  function off<K extends keyof E>(evt: K, fn: (...args: any[]) => void) {
    listeners.get(evt)?.delete(fn as any)
  }

  function emitImpl(evt: keyof E, ...args: any[]) {
    rawEmit?.(evt as any, ...args)
    listeners.get(evt)?.forEach((fn) => fn(...args))
  }

  const emit = emitImpl as EmitFn<E>

  return { on, off, emit }
}
