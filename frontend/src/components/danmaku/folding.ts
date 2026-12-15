/**
 * 重复弹幕归一化 key（对齐参照端 dmFoldKey）。
 *
 * 只保留字母、数字、组合标记与表情（So），忽略标点、空白，统一转小写；
 * 因此「来了, 来了！」「来 了~」「来了」视为同一条，折叠计数。
 */

const KEEP_RE = /\p{L}|\p{N}|\p{M}|\p{So}/u

export function foldKey(text: string): string {
  let key = ''
  for (const ch of text) {
    if (KEEP_RE.test(ch)) key += ch.toLowerCase()
  }
  // 纯标点/空文本按原文自身归组，避免互相并到一起。
  return key || text
}
