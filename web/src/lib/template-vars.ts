export type TemplateScene = 'delivery' | 'autoreply' | 'nudge' | 'rate'

export interface TemplateVarDef {
  token: string
  label: string
  description?: string
  sample: string
  scenes: TemplateScene[]
}

export interface TemplateLintIssue {
  kind: 'unclosed_brace' | 'unknown_var' | 'missing_content'
  message: string
  token?: string
  suggestion?: string
  blocking: boolean
}

export const TEMPLATE_VARS: TemplateVarDef[] = [
  {
    token: '{{content}}',
    label: '发货卡密/内容',
    description: '自动替换为本次发放的卡密或固定文本；多件自动编号换行',
    sample: 'VIP-9K3M-72PX-88QA',
    scenes: ['delivery'],
  },
  {
    token: '{{order_no}}',
    label: '订单号',
    description: '19 位闲鱼或渠道订单编号',
    sample: '5127635378241018940',
    scenes: ['delivery', 'nudge', 'rate'],
  },
  {
    token: '{{product_name}}',
    label: '规则名称',
    description: '当前命中的自动发货规则名称',
    sample: '会员月卡自动秒发',
    scenes: ['delivery', 'nudge', 'rate'],
  },
  {
    token: '{{item_title}}',
    label: '宝贝标题',
    description: '买家拍下的宝贝标题',
    sample: '会员月卡自动秒发 24小时值守',
    scenes: ['delivery', 'nudge', 'rate'],
  },
  {
    token: '{{buyer_nick}}',
    label: '买家昵称',
    description: '买家昵称（缺省自动回退买家 ID 或“亲”）',
    sample: '闲鱼买家小王',
    scenes: ['delivery', 'nudge', 'rate'],
  },
  {
    token: '{{quantity}}',
    label: '购买数量',
    description: '买家拍下的件数',
    sample: '1',
    scenes: ['delivery', 'nudge', 'rate'],
  },
  {
    token: '{{sku_spec}}',
    label: '拍下规格',
    description: '多规格宝贝买家所选规格（如月卡/年卡）',
    sample: '月卡（30天）',
    scenes: ['delivery', 'nudge', 'rate'],
  },
  {
    token: '{{amount_cny}}',
    label: '实付金额',
    description: '订单实付人民币金额（元）',
    sample: '19.90',
    scenes: ['delivery', 'nudge', 'rate'],
  },
]

const CONTENT_SLOT_TOKENS = [
  '{{codes}}',
  '{{code}}',
  '{{content}}',
  '{{delivered}}',
  '{{card}}',
  '{codes}',
  '{code}',
  '{content}',
  '{delivered}',
  '{card}',
] as const

const CONTENT_VAR_NAMES = new Set(['content', 'code', 'codes', 'card', 'delivered'])

const DELIVERY_META_VAR_NAMES = new Set([
  'order_no',
  'order_id',
  'product_name',
  'item_title',
  'item_id',
  'buyer_nick',
  'buyer_id',
  'quantity',
  'sku_spec',
  'sku_code',
  'amount_cny',
])

const POST_SALE_META_VAR_NAMES = new Set([
  'buyer_nick',
  'buyer_id',
  'order_no',
  'order_id',
  'item_title',
  'product_name',
  'quantity',
  'amount_cny',
  'sku_spec',
])

const COMMON_TYPO_SUGGESTIONS: Record<string, string> = {
  conent: '{{content}}',
  contnet: '{{content}}',
  cotent: '{{content}}',
  contents: '{{content}}',
  cards: '{{content}}',
  key: '{{content}}',
  keys: '{{content}}',
  secret: '{{content}}',
  password: '{{content}}',
  pwd: '{{content}}',
  cdk: '{{content}}',
  cdkey: '{{content}}',
  orderno: '{{order_no}}',
  orderid: '{{order_no}}',
  order: '{{order_no}}',
  order_num: '{{order_no}}',
  order_number: '{{order_no}}',
  buyernick: '{{buyer_nick}}',
  buyername: '{{buyer_nick}}',
  buyer_name: '{{buyer_nick}}',
  buyer: '{{buyer_nick}}',
  nick: '{{buyer_nick}}',
  nickname: '{{buyer_nick}}',
  username: '{{buyer_nick}}',
  itemtitle: '{{item_title}}',
  title: '{{item_title}}',
  goodstitle: '{{item_title}}',
  productname: '{{product_name}}',
  product: '{{product_name}}',
  rulename: '{{product_name}}',
  qty: '{{quantity}}',
  count: '{{quantity}}',
  num: '{{quantity}}',
  spec: '{{sku_spec}}',
  skuspec: '{{sku_spec}}',
  sku: '{{sku_spec}}',
  amount: '{{amount_cny}}',
  price: '{{amount_cny}}',
  money: '{{amount_cny}}',
}

export function getSceneVars(scene: TemplateScene): TemplateVarDef[] {
  return TEMPLATE_VARS.filter((v) => v.scenes.includes(scene))
}

export function hasContentPlaceholder(template: string): boolean {
  if (!template) return false
  return CONTENT_SLOT_TOKENS.some((tok) => template.includes(tok))
}

function isAllowedVarForScene(varName: string, scene: TemplateScene): boolean {
  if (scene === 'autoreply') {
    return false
  }
  if (scene === 'delivery') {
    return CONTENT_VAR_NAMES.has(varName) || DELIVERY_META_VAR_NAMES.has(varName)
  }
  // nudge | rate
  return POST_SALE_META_VAR_NAMES.has(varName)
}

function suggestCanonicalToken(rawName: string, scene: TemplateScene): string | undefined {
  const normalized = rawName.trim().toLowerCase().replace(/[\s-]+/g, '_')
  if (!normalized) return undefined

  if (scene !== 'autoreply') {
    if (isAllowedVarForScene(normalized, scene)) {
      const canonical =
        normalized === 'code' || normalized === 'codes' || normalized === 'card' || normalized === 'delivered'
          ? 'content'
          : normalized === 'order_id'
            ? 'order_no'
            : normalized === 'buyer_id'
              ? 'buyer_nick'
              : normalized
      return `{{${canonical}}}`
    }
    const compact = normalized.replace(/_/g, '')
    const mapped = COMMON_TYPO_SUGGESTIONS[normalized] ?? COMMON_TYPO_SUGGESTIONS[compact]
    if (mapped) {
      if (mapped === '{{content}}' && scene !== 'delivery') {
        return undefined
      }
      return mapped
    }
  }
  return undefined
}

function buildUnknownVarMessage(rawToken: string, innerName: string, scene: TemplateScene): string {
  if (scene === 'autoreply') {
    return `售前关键词自动回复触发时买家尚未下单，不支持动态变量 ${rawToken}（会按原样发送给买家）`
  }
  const trimmed = innerName.trim()
  if (!trimmed) {
    return `发现空变量占位符 ${rawToken}，请删除或填入有效变量`
  }
  if ((scene === 'nudge' || scene === 'rate') && CONTENT_VAR_NAMES.has(trimmed.toLowerCase())) {
    return `${scene === 'nudge' ? '催收' : '评价'}话术不支持卡密变量 ${rawToken}，仅支持订单信息变量（如 {{buyer_nick}}、{{order_no}}）`
  }
  const suggestion = suggestCanonicalToken(trimmed, scene)
  if (suggestion) {
    if (innerName !== trimmed && `{{${trimmed}}}` === suggestion) {
      return `变量花括号内不能包含空格：${rawToken} 应写为 ${suggestion}`
    }
    return `无法识别的变量 ${rawToken}，您是否想输入 ${suggestion}？`
  }
  return `无法识别的变量 ${rawToken}，请检查拼写或点击上方变量标签插入`
}

export function lintTemplate(
  template: string,
  scene: TemplateScene,
  deliveryMode?: string
): {
  valid: boolean
  blocking: boolean
  issues: TemplateLintIssue[]
} {
  const issues: TemplateLintIssue[] = []
  const src = template ?? ''
  const len = src.length
  let i = 0

  while (i < len) {
    const ch = src[i]
    if (ch === '{') {
      let openCount = 0
      while (i + openCount < len && src[i + openCount] === '{') {
        openCount++
      }
      const contentStart = i + openCount
      let j = contentStart
      while (j < len && src[j] !== '{' && src[j] !== '}' && src[j] !== '\n' && src[j] !== '\r') {
        j++
      }
      let closeCount = 0
      while (j + closeCount < len && src[j + closeCount] === '}') {
        closeCount++
      }

      const rawToken = src.slice(i, j + closeCount)
      const inner = src.slice(contentStart, j)

      if (closeCount === 0) {
        const snippet = src.slice(i, Math.min(j, i + 24))
        issues.push({
          kind: 'unclosed_brace',
          token: snippet,
          message: `存在未闭合的左花括号 “${snippet}”，请补全闭合花括号或删除多余的 “{”`,
          blocking: true,
        })
        i = j
        continue
      }

      if (openCount !== closeCount || openCount > 2) {
        const trimmedInner = inner.trim()
        const candidateSuggestion =
          trimmedInner && scene !== 'autoreply' && isAllowedVarForScene(trimmedInner, scene)
            ? `{{${trimmedInner}}}`
            : trimmedInner
              ? suggestCanonicalToken(trimmedInner, scene)
              : undefined
        const hint = candidateSuggestion ? `（建议改为 ${candidateSuggestion}）` : ''
        issues.push({
          kind: 'unclosed_brace',
          token: rawToken,
          suggestion: candidateSuggestion,
          message: `花括号数量不匹配：“${rawToken}” 左右括号不成对${hint}`,
          blocking: true,
        })
        i = j + closeCount
        continue
      }

      // openCount === closeCount === 1 or 2
      if (scene === 'autoreply') {
        // In autoreply, flag any {{...}} and any single-brace token that looks like a template placeholder
        const looksLikePlaceholder = openCount === 2 || /^[a-zA-Z_][a-zA-Z0-9_]*$/.test(inner.trim())
        if (looksLikePlaceholder) {
          issues.push({
            kind: 'unknown_var',
            token: rawToken,
            suggestion: '',
            message: buildUnknownVarMessage(rawToken, inner, scene),
            blocking: true,
          })
        }
      } else if (!inner || !isAllowedVarForScene(inner, scene)) {
        issues.push({
          kind: 'unknown_var',
          token: rawToken,
          suggestion: suggestCanonicalToken(inner.trim(), scene),
          message: buildUnknownVarMessage(rawToken, inner, scene),
          blocking: true,
        })
      }

      i = j + closeCount
      continue
    }

    if (ch === '}') {
      let closeCount = 0
      while (i + closeCount < len && src[i + closeCount] === '}') {
        closeCount++
      }
      const rawClose = src.slice(i, i + closeCount)
      issues.push({
        kind: 'unclosed_brace',
        token: rawClose,
        message: `存在多余的右花括号 “${rawClose}”，缺少匹配的左花括号`,
        blocking: true,
      })
      i += closeCount
      continue
    }

    i++
  }

  const normalizedMode = deliveryMode?.trim().toLowerCase()
  if (scene === 'delivery' && normalizedMode && normalizedMode !== 'text' && !hasContentPlaceholder(src)) {
    issues.push({
      kind: 'missing_content',
      token: '{{content}}',
      message: '当前为卡密/代发模式，话术中未包含 {{content}} 卡密占位符，直接保存可能导致买家收不到卡密',
      blocking: true,
    })
  }

  const blocking = issues.some((issue) => issue.blocking)
  return {
    valid: issues.length === 0,
    blocking,
    issues,
  }
}

function formatDeliveredItemsPreview(items: string[]): string {
  const cleaned: string[] = []
  let hasMultiLine = false
  for (const raw of items) {
    const s = raw.trim()
    if (!s) continue
    if (s.includes('\n')) {
      hasMultiLine = true
    }
    cleaned.push(s)
  }
  if (cleaned.length === 0) return ''
  if (cleaned.length === 1) return cleaned[0]
  return cleaned
    .map((item, idx) => (hasMultiLine ? `【第 ${idx + 1} 件】\n${item}` : `${idx + 1}. ${item}`))
    .join(hasMultiLine ? '\n\n' : '\n')
}

function replaceContentSlotPreview(src: string, token: string, formatted: string, multiItem: boolean): string {
  if (!src.includes(token)) return src
  if (!multiItem || !formatted || !formatted.includes('\n')) {
    return src.split(token).join(formatted)
  }
  let out = ''
  let rem = src
  while (true) {
    const idx = rem.indexOf(token)
    if (idx < 0) {
      out += rem
      break
    }
    const prefix = rem.slice(0, idx)
    out += prefix
    let needLeadingNL = false
    if (prefix.length > 0 && !prefix.endsWith('\n')) {
      const lastNL = prefix.lastIndexOf('\n')
      const linePrefix = prefix.slice(lastNL + 1)
      if (linePrefix.trim() !== '') {
        needLeadingNL = true
      }
    }
    if (needLeadingNL) {
      out += '\n'
    }
    out += formatted
    rem = rem.slice(idx + token.length)
  }
  return out
}

export function renderTemplatePreview(
  template: string,
  scene: TemplateScene,
  opts?: { multiQty?: boolean; sampleContent?: string; productName?: string }
): string {
  if (scene === 'autoreply') {
    return template
  }

  const multiQty = Boolean(opts?.multiQty)
  const productName = opts?.productName?.trim() || '会员月卡自动秒发'
  const baseSample = opts?.sampleContent?.trim() || 'VIP-9K3M-72PX-88QA'
  const items = multiQty
    ? [baseSample, opts?.sampleContent?.trim() ? `${baseSample}-02` : 'VIP-4H8N-15TZ-63WC']
    : [baseSample]

  const formatted = formatDeliveredItemsPreview(items)
  const trimmed = template.trim()
  if (!trimmed) {
    return scene === 'delivery' ? formatted : ''
  }

  let rendered = trimmed
  if (scene === 'delivery') {
    const multiItem = items.length > 1 || (items.length === 1 && formatted.includes('\n'))
    for (const tok of CONTENT_SLOT_TOKENS) {
      rendered = replaceContentSlotPreview(rendered, tok, formatted, multiItem)
    }
  }

  const metaValues: Array<[string, string]> = [
    ['{{order_no}}', '5127635378241018940'],
    ['{{order_id}}', '5127635378241018940'],
    ['{{buyer_nick}}', '闲鱼买家小王'],
    ['{{buyer_id}}', '闲鱼买家小王'],
    ['{{item_id}}', '893412057391'],
    ['{{item_title}}', `${productName} 24小时值守`],
    ['{{product_name}}', productName],
    ['{{amount_cny}}', multiQty ? '39.80' : '19.90'],
    ['{{quantity}}', multiQty ? '2' : '1'],
    ['{{sku_code}}', 'VIP-MONTH-30D'],
    ['{{sku_spec}}', '月卡（30天）'],
    ['{order_no}', '5127635378241018940'],
    ['{order_id}', '5127635378241018940'],
    ['{buyer_nick}', '闲鱼买家小王'],
    ['{buyer_id}', '闲鱼买家小王'],
    ['{item_id}', '893412057391'],
    ['{item_title}', `${productName} 24小时值守`],
    ['{product_name}', productName],
    ['{amount_cny}', multiQty ? '39.80' : '19.90'],
    ['{quantity}', multiQty ? '2' : '1'],
    ['{sku_code}', 'VIP-MONTH-30D'],
    ['{sku_spec}', '月卡（30天）'],
  ]

  for (const [tok, val] of metaValues) {
    if (rendered.includes(tok)) {
      rendered = rendered.split(tok).join(val)
    }
  }

  return rendered
}
