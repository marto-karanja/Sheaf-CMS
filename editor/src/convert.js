// Conversion between the sheaf block tree (the source of truth, see
// internal/content) and ProseMirror/TipTap JSON. Pure functions, no DOM:
// tested with `node --test`.

const ID_ALPHABET = 'abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789'

export function newId() {
  const bytes = new Uint8Array(6)
  globalThis.crypto.getRandomValues(bytes)
  let s = 'b_'
  for (const b of bytes) s += ID_ALPHABET[b % ID_ALPHABET.length]
  return s
}

const MARK_TO_PM = { bold: 'bold', italic: 'italic', underline: 'underline', strike: 'strike', code: 'code', highlight: 'highlight', sub: 'subscript', sup: 'superscript' }
const MARK_FROM_PM = Object.fromEntries(Object.entries(MARK_TO_PM).map(([k, v]) => [v, k]))
const MARK_ORDER = Object.keys(MARK_TO_PM)

// Block types edited as atoms: their props live in one `props` attribute and
// are changed in the block settings panel.
export const ATOMS = { image: 'sheafImage', button: 'sheafButton', html: 'htmlBlock', embed: 'embed' }
const ATOM_FROM_PM = Object.fromEntries(Object.entries(ATOMS).map(([k, v]) => [v, k]))

// ---------- inline ----------

export function inlineToPM(runs) {
  const out = []
  for (const run of runs || []) {
    const marks = []
    for (const m of run.marks || []) {
      if (MARK_TO_PM[m]) marks.push({ type: MARK_TO_PM[m] })
    }
    if (run.href) marks.push({ type: 'link', attrs: { href: run.href } })
    const parts = String(run.text ?? '').split('\n')
    parts.forEach((part, i) => {
      if (i > 0) out.push(marks.length ? { type: 'hardBreak', marks } : { type: 'hardBreak' })
      if (part !== '') out.push(marks.length ? { type: 'text', text: part, marks } : { type: 'text', text: part })
    })
  }
  return out
}

export function pmToInline(nodes) {
  const runs = []
  let carry = null // marks of the previous text, for hard breaks
  for (const n of nodes || []) {
    let run
    if (n.type === 'text') {
      run = { text: n.text || '' }
      const marks = []
      for (const m of n.marks || []) {
        if (m.type === 'link') {
          if (m.attrs && m.attrs.href) run.href = m.attrs.href
        } else if (MARK_FROM_PM[m.type]) {
          marks.push(MARK_FROM_PM[m.type])
        }
      }
      marks.sort((a, b) => MARK_ORDER.indexOf(a) - MARK_ORDER.indexOf(b))
      if (marks.length) run.marks = marks
      carry = run
    } else if (n.type === 'hardBreak') {
      run = { text: '\n' }
      const src = n.marks ? textRun(n) : carry
      if (src && src.marks) run.marks = src.marks
      if (src && src.href) run.href = src.href
    } else {
      continue
    }
    const prev = runs[runs.length - 1]
    if (prev && sameFormat(prev, run)) prev.text += run.text
    else runs.push(run)
  }
  return runs
}

function sameFormat(a, b) {
  return (a.href || '') === (b.href || '') && (a.marks || []).join(',') === (b.marks || []).join(',')
}

// ---------- blocks ----------

function clean(obj) {
  const out = {}
  for (const [k, v] of Object.entries(obj || {})) {
    if (v === null || v === undefined || v === '') continue
    out[k] = v
  }
  return out
}

function emptyParagraph() {
  return { type: 'paragraph', attrs: { id: newId() } }
}

export function blockToPM(b) {
  const p = b.props || {}
  const kids = () => (b.children || []).map(blockToPM)
  switch (b.type) {
    case 'paragraph':
      return withContent({ type: 'paragraph', attrs: { id: b.id, align: p.align ?? null } }, inlineToPM(b.content))
    case 'heading':
      return withContent({ type: 'heading', attrs: { id: b.id, level: p.level ?? 2, anchor: p.anchor ?? null } }, inlineToPM(b.content))
    case 'list': {
      const items = (b.children || []).map(blockToPM)
      if (!items.length) items.push({ type: 'listItem', attrs: { id: newId() }, content: [{ type: 'paragraph' }] })
      return p.ordered
        ? { type: 'orderedList', attrs: { id: b.id, start: p.start ?? 1 }, content: items }
        : { type: 'bulletList', attrs: { id: b.id }, content: items }
    }
    case 'list_item':
      return {
        type: 'listItem',
        attrs: { id: b.id, checked: p.checked ?? null },
        content: [withContent({ type: 'paragraph' }, inlineToPM(b.content)), ...kids()],
      }
    case 'quote':
      return { type: 'blockquote', attrs: { id: b.id, cite: p.cite ?? null }, content: nonEmpty(kids()) }
    case 'code': {
      const text = (b.content || []).map(r => r.text).join('')
      return withContent({ type: 'codeBlock', attrs: { id: b.id, language: p.language ?? null } }, text ? [{ type: 'text', text }] : [])
    }
    case 'callout':
      return { type: 'callout', attrs: { id: b.id, tone: p.tone ?? 'info', title: p.title ?? null }, content: nonEmpty(kids()) }
    case 'divider':
      return { type: 'horizontalRule', attrs: { id: b.id } }
    case 'table': {
      const rows = Array.isArray(p.rows) && p.rows.length ? p.rows : [[[]]]
      return {
        type: 'table',
        attrs: { id: b.id, caption: p.caption ?? null },
        content: rows.map((row, i) => ({
          type: 'tableRow',
          content: (row.length ? row : [[]]).map(cell => ({
            type: p.header_row && i === 0 ? 'tableHeader' : 'tableCell',
            content: [withContent({ type: 'paragraph' }, inlineToPM(cell))],
          })),
        })),
      }
    }
    case 'columns':
      return { type: 'columns', attrs: { id: b.id, layout: p.layout ?? null }, content: kids() }
    case 'column':
      return { type: 'column', attrs: { id: b.id }, content: nonEmpty(kids()) }
    case 'section':
      return { type: 'section', attrs: { id: b.id, props: p }, content: kids() }
  }
  if (ATOMS[b.type]) return { type: ATOMS[b.type], attrs: { id: b.id, props: p } }
  // Unknown to this editor: keep the block exactly as it is.
  return { type: 'rawBlock', attrs: { id: b.id, block: b } }
}

function withContent(node, content) {
  if (content && content.length) node.content = content
  return node
}

function nonEmpty(list) {
  return list.length ? list : [emptyParagraph()]
}

export function docToPM(doc) {
  const content = (doc.blocks || []).map(blockToPM)
  return { type: 'doc', content: content.length ? content : [emptyParagraph()] }
}

function idOf(n) {
  return (n.attrs && n.attrs.id) || newId()
}

function childBlocks(n) {
  return (n.content || []).map(pmToBlock).filter(Boolean)
}

export function pmToBlock(n) {
  const a = n.attrs || {}
  switch (n.type) {
    case 'paragraph':
      return block(idOf(n), 'paragraph', clean({ align: a.align }), pmToInline(n.content))
    case 'heading':
      return block(idOf(n), 'heading', clean({ level: a.level || 2, anchor: a.anchor }), pmToInline(n.content))
    case 'bulletList':
      return block(idOf(n), 'list', {}, null, childBlocks(n))
    case 'orderedList':
      return block(idOf(n), 'list', clean({ ordered: true, start: a.start && a.start !== 1 ? a.start : null }), null, childBlocks(n))
    case 'listItem': {
      // First paragraph is the item's text; nested lists are children;
      // anything else (pasted blocks) is folded into the text.
      let runs = []
      const children = []
      let first = true
      for (const c of n.content || []) {
        if (c.type === 'bulletList' || c.type === 'orderedList') {
          children.push(pmToBlock(c))
        } else {
          const r = c.type === 'paragraph' || c.type === 'heading' ? pmToInline(c.content) : [{ text: textOf(c) }]
          if (!first && r.length) runs.push({ text: '\n' })
          runs = runs.concat(r)
          first = false
        }
      }
      return block(idOf(n), 'list_item', clean({ checked: a.checked }), mergeRuns(runs), children)
    }
    case 'blockquote':
      return block(idOf(n), 'quote', clean({ cite: a.cite }), null, childBlocks(n))
    case 'codeBlock':
      return block(idOf(n), 'code', clean({ language: a.language }), textOf(n) ? [{ text: textOf(n) }] : [])
    case 'callout':
      return block(idOf(n), 'callout', clean({ tone: a.tone, title: a.title }), null, childBlocks(n))
    case 'horizontalRule':
      return block(idOf(n), 'divider', {})
    case 'table': {
      const rows = []
      let headerRow = false
      ;(n.content || []).forEach((row, i) => {
        const cells = (row.content || []).map(cell => {
          let runs = []
          ;(cell.content || []).forEach((para, j) => {
            if (j > 0) runs.push({ text: '\n' })
            runs = runs.concat(pmToInline(para.content))
          })
          return mergeRuns(runs)
        })
        if (i === 0 && row.content && row.content.length && row.content.every(c => c.type === 'tableHeader')) headerRow = true
        rows.push(cells)
      })
      return block(idOf(n), 'table', clean({ header_row: headerRow || null, caption: a.caption, rows }))
    }
    case 'columns':
      return block(idOf(n), 'columns', clean({ layout: a.layout }), null, childBlocks(n))
    case 'column':
      return block(idOf(n), 'column', {}, null, childBlocks(n))
    case 'section':
      return block(idOf(n), 'section', { ...(a.props || {}) }, null, childBlocks(n))
    case 'rawBlock':
      return a.block ? JSON.parse(JSON.stringify(a.block)) : null
  }
  if (ATOM_FROM_PM[n.type]) return block(idOf(n), ATOM_FROM_PM[n.type], defined(a.props))
  return null
}

function mergeRuns(runs) {
  const out = []
  for (const r of runs) {
    const prev = out[out.length - 1]
    if (prev && sameFormat(prev, r)) prev.text += r.text
    else out.push({ ...r })
  }
  return out
}

function textOf(n) {
  if (n.type === 'text') return n.text || ''
  if (n.type === 'hardBreak') return '\n'
  return (n.content || []).map(textOf).join('')
}

function block(id, type, props, content, children) {
  const b = { id, type }
  if (props && Object.keys(props).length) b.props = props
  if (content && content.length) b.content = content
  if (children && children.length) b.children = children
  return b
}

export function pmToDoc(pm) {
  return { schema: 1, blocks: (pm.content || []).map(pmToBlock).filter(Boolean) }
}

// Canonical JSON for change detection (key order independent).
export function canonical(v) {
  if (Array.isArray(v)) return '[' + v.map(canonical).join(',') + ']'
  if (v && typeof v === 'object') {
    return '{' + Object.keys(v).sort().filter(k => v[k] !== undefined).map(k => JSON.stringify(k) + ':' + canonical(v[k])).join(',') + '}'
  }
  return JSON.stringify(v)
}

function textRun(n) {
  return pmToInline([{ type: 'text', text: 'x', marks: n.marks }])[0]
}

// defined drops null and undefined but keeps empty strings (an image's empty
// alt means "decorative" and is required).
function defined(obj) {
  const out = {}
  for (const [k, v] of Object.entries(obj || {})) {
    if (v !== null && v !== undefined) out[k] = v
  }
  return out
}
