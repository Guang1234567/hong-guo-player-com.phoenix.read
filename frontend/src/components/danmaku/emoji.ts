/**
 * 弹幕方括号表情解析。
 *
 * 参照仓（MyDouyin）的表情来自服务端下发的图片 URL；本仓 SDK 未封装表情列表，
 * 因此这里内置一份「[名字] -> Unicode 表情字符」本地码表，离线可用。别名名
 * （红果/番茄短称）一并收录，未命中码表的括号原样保留为文本。
 */

export type DmSpan =
  | { kind: 'text'; value: string }
  | { kind: 'emoji'; value: string }

/** [名字] -> Unicode emoji。键不带外层方括号。 */
const EMOJI_MAP: Record<string, string> = {
  // 截图/常见红果弹幕
  送花: '💐',
  爱慕: '😍',
  飞吻: '😘',
  KISS: '😘',
  kiss: '😘',
  萌: '🥰',
  舔屏: '😋',
  送心: '💗',
  比心: '💗',
  石化: '🫠',
  笑哭: '😂',
  大笑: '😆',
  偷笑: '🤭',
  尬笑: '😅',
  奸笑: '😈',
  鼓掌: '👏',
  爱心: '❤️',
  微笑: '🙂',
  赞: '👍',
  害羞: '😊',
  玫瑰: '🌹',
  玫瑰花: '🌹',

  // 情绪：喜 / 乐
  色: '😏',
  爽: '🥳',
  好开心: '🥳',
  开心: '🥳',
  星星眼: '✨',
  没看够: '✨',
  哈哈: '😄',
  哈哈哈: '😆',
  笑: '🙂',
  破涕为笑: '😂',
  捂脸哭: '😂',
  哭笑: '😂',
  吐舌: '😛',
  吐舌头: '😛',

  // 情绪：哀 / 怒 / 惊 / 窘
  哭: '😭',
  流泪: '🥲',
  泪: '🥲',
  悲伤: '😭',
  难过: '😔',
  快哭了: '😢',
  恐惧: '😨',
  紧张: '😰',
  怒: '😠',
  发怒: '😠',
  生气: '😠',
  震惊: '😲',
  惊呆: '😲',
  吃惊: '😲',
  惊讶: '😲',
  无语: '😑',
  无语流汗: '😑',
  尴尬: '😅',
  尴尬流汗: '😅',
  汗: '😓',
  擦汗: '😓',
  流汗: '😓',
  嫌弃: '😒',
  鄙视: '😒',
  捂脸: '😂',
  委屈: '🥺',

  // 动作 / 物品 / 动物
  拳头: '✊',
  重拳出击: '✊',
  祈祷: '🙏',
  黄脸祈祷: '🙏',
  求爆更: '🙏',
  求求了: '🙏',
  催更: '🙏',
  奋斗: '💪',
  赶稿中: '💪',
  加油: '💪',
  一起加油: '💪',
  敬礼: '🫡',
  干杯: '🥂',
  黄脸干杯: '🥂',
  抱抱: '🤗',
  抱抱你: '🤗',
  牛: '👍',
  强: '👍',
  狗头: '🐶',
  二哈: '🐶',
  菜: '🐶',
  菜狗: '🐶',
  心动: '❤️',
  爱了: '❤️',

  思考: '🤔',
  翻白眼: '🙄',
  撇嘴: '😕',
  码住: '📌',
  OK: '👌',
  哈欠: '🥱',
  睡觉: '😴',
  钱: '💰',

  // 疑问 / 围观
  什么: '❓',
  疑问: '❓',
  疑惑: '❓',
  探究: '👀',
  暗中观察: '👀',
  盯: '👀',
  吃瓜: '🍉',
  吃瓜群众: '🍉',
  酷: '😎',
  酷拽: '😎',
  懂了: '👌',
}

/** 匹配 [名字]，名字长度 1~8，不含嵌套方括号（与参照端 emojiName 同口径）。 */
const EMOJI_RE = /\[[^\[\]]{1,8}\]/g

/**
 * 把一条弹幕文本切成「普通文本 / 表情」片段。命中码表的括号替换为表情字符，
 * 未命中的括号按普通文本保留。
 */
export function splitSpans(text: string): DmSpan[] {
  if (!text || !text.includes('[')) return [{ kind: 'text', value: text }]

  const spans: DmSpan[] = []
  let last = 0
  EMOJI_RE.lastIndex = 0
  for (const match of text.matchAll(EMOJI_RE)) {
    const idx = match.index ?? 0
    if (idx > last) spans.push({ kind: 'text', value: text.slice(last, idx) })
    const name = match[0].slice(1, -1)
    const emoji = EMOJI_MAP[name]
    if (emoji) {
      spans.push({ kind: 'emoji', value: emoji })
    } else {
      // 未收录：保留原括号文本
      spans.push({ kind: 'text', value: match[0] })
    }
    last = idx + match[0].length
  }
  if (last < text.length) spans.push({ kind: 'text', value: text.slice(last) })
  return spans
}

/** 估算片段的显示宽度（px），用于轨道避让。中文 1em，ASCII 约 0.55em，表情约 1.3em。 */
export function spanWidthEm(spans: DmSpan[]): number {
  let em = 0
  for (const span of spans) {
    if (span.kind === 'emoji') {
      em += 1.3
      continue
    }
    for (const ch of span.value) {
      em += /[\x00-\x7F]/.test(ch) ? 0.55 : 1
    }
  }
  return em
}
