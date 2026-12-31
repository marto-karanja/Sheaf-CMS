// sheaf block editor: TipTap on top of the block tree. Loaded only on editor
// pages. The page provides:
//   <script type="application/json" id="sheaf-doc">   the entry document
//   <script type="application/json" id="sheaf-entry"> ids, urls, permissions
//   <form id="meta">                                 sidebar fields
// Saves send the whole document; the server turns it into block ops.
import { Editor } from '@tiptap/core'
import StarterKit from '@tiptap/starter-kit'
import { ListItem } from '@tiptap/extension-list'
import { Table, TableRow, TableHeader, TableCell } from '@tiptap/extension-table'
import Highlight from '@tiptap/extension-highlight'
import Subscript from '@tiptap/extension-subscript'
import Superscript from '@tiptap/extension-superscript'
import { Placeholder } from '@tiptap/extensions'
import BubbleMenu from '@tiptap/extension-bubble-menu'
import DragHandle from '@tiptap/extension-drag-handle'
import { NodeSelection, TextSelection } from '@tiptap/pm/state'
import { docToPM, pmToDoc, canonical } from './convert.js'
import { BlockIds, NoteMarks, Callout, Columns, Column, Section, SheafImage, SheafButton, Embed, HtmlBlock, RawBlock } from './nodes.js'
import { seoChecks } from './seo.js'

const $ = (sel, root = document) => root.querySelector(sel)
const $$ = (sel, root = document) => [...root.querySelectorAll(sel)]
const LINK_RE = /^(https?:\/\/|mailto:|tel:|\/|#)\S*$/

const cfg = JSON.parse($('#sheaf-entry').textContent)
const initialDoc = JSON.parse($('#sheaf-doc').textContent)
let version = cfg.version
let mode = cfg.mode // edit | suggest | read
let savedDoc = canonical(initialDoc.blocks)
let savedMeta = null
let saving = false
let ready = false // set once every part below is initialised

function el(tag, attrs = {}, ...kids) {
  const e = document.createElement(tag)
  for (const [k, v] of Object.entries(attrs)) {
    if (k === 'class') e.className = v
    else if (k.startsWith('on')) e.addEventListener(k.slice(2), v)
    else if (v === true) e.setAttribute(k, '')
    else if (v !== false && v != null) e.setAttribute(k, v)
  }
  for (const k of kids.flat()) if (k != null) e.append(k)
  return e
}

function status(msg, kind = '') {
  const s = $('#save-status')
  if (!s) return
  s.textContent = msg
  s.dataset.kind = kind
}

async function api(path, body, method = 'POST') {
  const isForm = body instanceof FormData
  const res = await fetch(cfg.base + path, {
    method,
    headers: { 'X-CSRF-Token': cfg.csrf, 'Accept': 'application/json', ...(isForm || !body ? {} : { 'Content-Type': 'application/json' }) },
    body: isForm ? body : body ? JSON.stringify(body) : undefined,
    credentials: 'same-origin',
  })
  let data = {}
  try { data = await res.json() } catch { data = { error: 'Unexpected response (' + res.status + ')' } }
  data._status = res.status
  return data
}

// ---------- editor ----------

const editor = new Editor({
  element: $('#editor'),
  editable: mode !== 'read',
  extensions: [
    StarterKit.configure({
      listItem: false,
      link: { openOnClick: false, autolink: true, HTMLAttributes: { target: null, rel: null }, isAllowedUri: url => LINK_RE.test(url) },
      heading: { levels: [1, 2, 3, 4, 5, 6] },
    }),
    ListItem.extend({ content: 'paragraph (bulletList | orderedList)?' }),
    Table.configure({ resizable: false }),
    TableRow,
    TableHeader.extend({ content: 'paragraph' }),
    TableCell.extend({ content: 'paragraph' }),
    Highlight, Subscript, Superscript,
    Placeholder.configure({ placeholder: 'Write, or type / for blocks…' }),
    BlockIds, NoteMarks, Callout, Columns, Column, Section, SheafImage, SheafButton, Embed, HtmlBlock, RawBlock,
    BubbleMenu.configure({
      element: $('#bubble'),
      shouldShow: ({ state }) => !state.selection.empty && !(state.selection instanceof NodeSelection) && mode !== 'read',
    }),
    DragHandle.configure({
      render() {
        return el('div', { class: 'ed-drag', title: 'Drag to move' }, '⋮⋮')
      },
    }),
  ],
  content: docToPM(initialDoc),
  editorProps: {
    attributes: { class: 'prose ed-prose', spellcheck: 'true', 'aria-label': 'Entry body' },
    handleKeyDown: (_view, ev) => slashKey(ev),
  },
  onUpdate: () => { if (ready) { markDirty(); slashCheck(); refreshSEO() } },
  onSelectionUpdate: () => { if (ready) { slashCheck(); renderSettings() } },
})
window.sheafEditor = editor
for (const id of cfg.note_blocks || []) editor.storage.noteMarks.ids.add(id)

function currentDoc() {
  return pmToDoc(editor.getJSON())
}

// ---------- meta form ----------

const metaForm = $('#meta')

function readMeta() {
  const f = new FormData(metaForm)
  const list = name => String(f.get(name) || '').split(',').map(s => s.trim()).filter(Boolean)
  const robots = [f.get('seo_noindex') ? 'noindex' : '', f.get('seo_nofollow') ? 'nofollow' : ''].filter(Boolean).join(', ')
  return {
    title: String($('#entry-title').value || '').trim(),
    slug: String(f.get('slug') || ''),
    excerpt: String(f.get('excerpt') || ''),
    author: String(f.get('author') || ''),
    featured_image: String(f.get('featured_image') || ''),
    published_at: f.get('published_at') ? new Date(String(f.get('published_at'))).toISOString() : null,
    categories: list('categories'),
    tags: list('tags'),
    seo: {
      title: String(f.get('seo_title') || ''),
      description: String(f.get('seo_description') || ''),
      canonical: String(f.get('seo_canonical') || ''),
      robots: robots || (cfg.robots_other || ''),
      og_image: String(f.get('seo_og_image') || ''),
    },
    fields: {
      focus_keyword: String(f.get('focus_keyword') || ''),
      comments_open: !!f.get('comments_open'),
    },
  }
}

function metaPatch(cur, base) {
  const patch = {}
  for (const k of ['title', 'slug', 'excerpt', 'author', 'featured_image', 'published_at']) {
    if (cur[k] !== base[k] && !(k === 'published_at' && cur[k] === null)) patch[k] = cur[k]
  }
  for (const k of ['categories', 'tags']) {
    if (cur[k].join('\n') !== base[k].join('\n')) patch[k] = cur[k]
  }
  const seo = {}
  for (const k of Object.keys(cur.seo)) if (cur.seo[k] !== base.seo[k]) seo[k] = cur.seo[k]
  if (Object.keys(seo).length) patch.seo = seo
  return patch
}

function fieldPatch(cur, base) {
  const out = {}
  for (const k of Object.keys(cur.fields)) if (cur.fields[k] !== base.fields[k]) out[k] = cur.fields[k]
  return out
}

savedMeta = readMeta()

function isDirty() {
  if (mode === 'read') return false
  const m = readMeta()
  return canonical(currentDoc().blocks) !== savedDoc || Object.keys(metaPatch(m, savedMeta)).length > 0 || Object.keys(fieldPatch(m, savedMeta)).length > 0
}

let dirtyTimer = null
function markDirty() {
  clearTimeout(dirtyTimer)
  dirtyTimer = setTimeout(() => {
    const d = isDirty()
    document.body.classList.toggle('is-dirty', d)
    if (d) {
      status('Unsaved changes', 'dirty')
      try { localStorage.setItem(backupKey(), JSON.stringify({ version, doc: currentDoc(), at: Date.now() })) } catch {}
    }
  }, 250)
}
metaForm.addEventListener('input', () => { markDirty(); refreshSEO() })
$('#entry-title').addEventListener('input', () => { markDirty(); refreshSEO() })

function backupKey() {
  return 'sheaf-backup:' + cfg.site + ':' + cfg.id
}

// Offer an unsaved local copy from a crashed or closed tab.
;(function offerBackup() {
  let b = null
  try { b = JSON.parse(localStorage.getItem(backupKey()) || 'null') } catch {}
  if (!b || b.version !== version || canonical(b.doc.blocks) === savedDoc || mode === 'read') return
  const bar = $('#notice')
  bar.hidden = false
  bar.replaceChildren(
    'This browser has unsaved changes to this entry from ' + new Date(b.at).toLocaleString() + '. ',
    el('button', { type: 'button', class: 'btn btn--small', onclick: () => { editor.commands.setContent(docToPM(b.doc)); bar.hidden = true; markDirty() } }, 'Restore them'),
    ' ',
    el('button', { type: 'button', class: 'btn btn--small btn--ghost', onclick: () => { localStorage.removeItem(backupKey()); bar.hidden = true } }, 'Discard'),
  )
})()

window.addEventListener('beforeunload', ev => {
  if (isDirty()) { ev.preventDefault(); ev.returnValue = '' }
})

// ---------- save ----------

async function save({ suggest = false, reason = '' } = {}) {
  if (saving || mode === 'read') return false
  const m = readMeta()
  const doc = currentDoc()
  const body = {
    base_version: version,
    doc: canonical(doc.blocks) !== savedDoc ? doc : null,
    meta: metaPatch(m, savedMeta),
    fields: fieldPatch(m, savedMeta),
    mode: suggest || mode === 'suggest' ? 'suggest' : 'edit',
    reason,
  }
  if (!body.doc && !Object.keys(body.meta).length && !Object.keys(body.fields).length) {
    status('No changes', 'ok')
    return true
  }
  saving = true
  status(body.mode === 'suggest' ? 'Sending suggestion…' : 'Saving…')
  try {
    const r = await api('/entries/' + cfg.id + '/save', body)
    if (r._status === 409 && r.clash) {
      showClash(r)
      status('Not saved: conflict', 'error')
      return false
    }
    if (r.error) {
      status(r.error, 'error')
      showErrors(r)
      return false
    }
    try { localStorage.removeItem(backupKey()) } catch {}
    if (r.suggestion_id) {
      // Suggestions leave the entry unchanged: reset to the live version.
      status('Suggestion #' + r.suggestion_id + ' sent for review', 'ok')
      editor.commands.setContent(docToPM(r.doc), { emitUpdate: false })
      savedDoc = canonical(r.doc.blocks)
      version = r.version
      return true
    }
    version = r.version
    if (r.rebased) {
      editor.commands.setContent(docToPM(r.doc), { emitUpdate: false })
      status('Saved (v' + version + '), merged with changes made meanwhile', 'ok')
    } else {
      status(r.unchanged ? 'No changes' : 'Saved (v' + version + ')', 'ok')
    }
    savedDoc = canonical((r.doc || doc).blocks)
    if (r.slug) metaForm.elements.slug.value = r.slug
    if (r.permalink) $$('[data-permalink]').forEach(a => { a.href = r.permalink; a.textContent = r.permalink })
    savedMeta = readMeta()
    document.body.classList.remove('is-dirty')
    document.body.dispatchEvent(new CustomEvent('entry-saved'))
    return true
  } catch (e) {
    status('Save failed: ' + e.message + '. Your changes are kept in this browser.', 'error')
    return false
  } finally {
    saving = false
  }
}
window.sheafSave = save

function showErrors(r) {
  const box = $('#notice')
  if (!r.details || !r.details.length) return
  box.hidden = false
  box.replaceChildren(el('strong', {}, 'The server rejected the change:'), el('ul', {}, r.details.map(d => el('li', {}, d))))
}

function showClash(r) {
  const box = $('#notice')
  box.hidden = false
  box.replaceChildren(
    el('p', {}, el('strong', {}, 'Someone else changed the same blocks'), ' (now version ' + r.current_version + '). Your version is still in the editor.'),
    el('p', {},
      el('button', { type: 'button', class: 'btn btn--small', onclick: () => { box.hidden = true; save({ suggest: true, reason: 'conflicting edit' }) } }, 'Send mine as a suggestion'),
      ' ',
      el('button', { type: 'button', class: 'btn btn--small btn--ghost', onclick: () => { if (confirm('Discard your unsaved changes and load the latest version?')) { window.onbeforeunload = null; savedDoc = canonical(currentDoc().blocks); location.reload() } } }, 'Load the latest version'),
    ),
  )
  for (const id of r.clash) editor.storage.noteMarks.ids.add(id)
  editor.view.dispatch(editor.state.tr.setMeta('noteMarks', true))
}

document.addEventListener('keydown', ev => {
  if ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === 's') {
    ev.preventDefault()
    save()
  }
})
$('#save-btn')?.addEventListener('click', () => save())
$('#suggest-btn')?.addEventListener('click', () => save({ suggest: true }))

// Workflow buttons (submit, publish, ...) save pending changes first.
for (const form of $$('form[data-workflow]')) {
  form.addEventListener('submit', async ev => {
    if (form.dataset.saved === '1') return
    if (!isDirty()) return
    ev.preventDefault()
    if (await save()) {
      form.dataset.saved = '1'
      form.querySelector('[name=base_version]')?.setAttribute('value', version)
      form.requestSubmit(ev.submitter)
    }
  })
}
document.body.addEventListener('entry-saved', () => {
  for (const i of $$('form[data-workflow] [name=base_version]')) i.value = version
})

// ---------- toolbar ----------

const BLOCKS = [
  { key: 'p', label: 'Paragraph', hint: 'text', run: c => c.setParagraph() },
  { key: 'h2', label: 'Heading 2', hint: 'h2 title', run: c => c.setHeading({ level: 2 }) },
  { key: 'h3', label: 'Heading 3', hint: 'h3 subtitle', run: c => c.setHeading({ level: 3 }) },
  { key: 'h4', label: 'Heading 4', hint: 'h4', run: c => c.setHeading({ level: 4 }) },
  { key: 'ul', label: 'Bulleted list', hint: 'ul bullet', run: c => c.toggleBulletList() },
  { key: 'ol', label: 'Numbered list', hint: 'ol ordered number', run: c => c.toggleOrderedList() },
  { key: 'quote', label: 'Quote', hint: 'blockquote', run: c => c.toggleBlockquote() },
  { key: 'code', label: 'Code', hint: 'pre', run: c => c.toggleCodeBlock() },
  { key: 'callout', label: 'Callout', hint: 'note tip warning', run: c => c.wrapIn('callout') },
  { key: 'image', label: 'Image', hint: 'picture photo media', run: () => pickMedia(m => insertAtom('sheafImage', { src: m.path, alt: m.alt || '', ...(m.width ? { width: m.width, height: m.height } : {}), media_id: String(m.id) })) },
  { key: 'button', label: 'Button', hint: 'cta link', run: () => insertAtom('sheafButton', { label: 'Read more', href: '/' }) },
  { key: 'table', label: 'Table', hint: 'grid', run: c => c.insertTable({ rows: 3, cols: 3, withHeaderRow: true }) },
  { key: 'columns', label: 'Columns', hint: 'two side', run: c => c.insertContent({ type: 'columns', attrs: { layout: '1:1' }, content: [col(), col()] }) },
  { key: 'divider', label: 'Divider', hint: 'hr rule', run: c => c.setHorizontalRule() },
  { key: 'embed', label: 'Embed / video', hint: 'youtube vimeo', run: () => { const url = prompt('Video or page URL (https://…)'); if (url) insertAtom('embed', { url }) } },
  { key: 'html', label: 'HTML', hint: 'raw markup', run: () => insertAtom('htmlBlock', { html: '' }) },
  ...((cfg.sections || []).map(s => ({ key: 'section-' + s.kind, label: 'Section: ' + s.kind, hint: 'section ' + (s.description || ''), run: c => c.insertContent({ type: 'section', attrs: { props: { kind: s.kind, ...(s.variants && s.variants.length ? { variant: s.variants[0] } : {}), data: {} } }, content: [{ type: 'paragraph' }] }) }))),
]

function col() {
  return { type: 'column', content: [{ type: 'paragraph' }] }
}

function insertAtom(type, props) {
  editor.chain().focus().insertContent({ type, attrs: { props } }).run()
  renderSettings()
}

function runBlock(b) {
  const chain = editor.chain().focus()
  b.run(chain)
  chain.run()
}

const toolbar = $('#toolbar')
if (toolbar && mode !== 'read') {
  const select = el('select', { 'aria-label': 'Block type', onchange: ev => { const b = BLOCKS.find(x => x.key === ev.target.value); if (b) runBlock(b); ev.target.value = '' } },
    el('option', { value: '' }, 'Insert / turn into…'), BLOCKS.map(b => el('option', { value: b.key }, b.label)))
  const btn = (label, title, fn, active) => {
    const b = el('button', { type: 'button', class: 'tb', title, 'aria-label': title, onclick: fn }, label)
    if (active) b.dataset.active = active
    return b
  }
  toolbar.append(
    select,
    btn('B', 'Bold (Ctrl+B)', () => editor.chain().focus().toggleBold().run(), 'bold'),
    btn('I', 'Italic (Ctrl+I)', () => editor.chain().focus().toggleItalic().run(), 'italic'),
    btn('🔗', 'Link (Ctrl+K)', setLink, 'link'),
    btn('•', 'Bulleted list', () => editor.chain().focus().toggleBulletList().run(), 'bulletList'),
    btn('1.', 'Numbered list', () => editor.chain().focus().toggleOrderedList().run(), 'orderedList'),
    btn('🖼', 'Image', () => runBlock(BLOCKS.find(b => b.key === 'image'))),
    btn('↑', 'Move block up (Alt+↑)', () => moveBlock(-1)),
    btn('↓', 'Move block down (Alt+↓)', () => moveBlock(1)),
    btn('↶', 'Undo (Ctrl+Z)', () => editor.chain().focus().undo().run()),
    btn('↷', 'Redo (Ctrl+Shift+Z)', () => editor.chain().focus().redo().run()),
  )
  editor.on('transaction', () => {
    for (const b of $$('[data-active]', toolbar)) b.classList.toggle('is-on', editor.isActive(b.dataset.active))
  })
}

// Bubble menu for marks.
const bubble = $('#bubble')
if (bubble) {
  const marks = [['B', 'bold', 'toggleBold'], ['I', 'italic', 'toggleItalic'], ['U', 'underline', 'toggleUnderline'], ['S', 'strike', 'toggleStrike'],
    ['</>', 'code', 'toggleCode'], ['▮', 'highlight', 'toggleHighlight'], ['x₂', 'subscript', 'toggleSubscript'], ['x²', 'superscript', 'toggleSuperscript']]
  for (const [label, name, cmd] of marks) {
    bubble.append(el('button', { type: 'button', class: 'tb', title: name, 'data-mark': name, onclick: () => editor.chain().focus()[cmd]().run() }, label))
  }
  bubble.append(el('button', { type: 'button', class: 'tb', title: 'Link', 'data-mark': 'link', onclick: setLink }, '🔗'))
  editor.on('selectionUpdate', () => {
    for (const b of $$('[data-mark]', bubble)) b.classList.toggle('is-on', editor.isActive(b.dataset.mark))
  })
}

function setLink() {
  const prev = editor.getAttributes('link').href || ''
  const url = prompt('Link address (https://…, /path/, #anchor, mailto:). Empty removes the link.', prev)
  if (url === null) return
  if (url === '') {
    editor.chain().focus().extendMarkRange('link').unsetLink().run()
    return
  }
  if (!LINK_RE.test(url)) {
    alert('Links must start with https://, http://, /, #, mailto: or tel:')
    return
  }
  editor.chain().focus().extendMarkRange('link').setLink({ href: url }).run()
}

editor.setOptions({
  editorProps: {
    ...editor.options.editorProps,
    handleKeyDown: (_view, ev) => {
      if (slashKey(ev)) return true
      if (ev.altKey && (ev.key === 'ArrowUp' || ev.key === 'ArrowDown')) {
        moveBlock(ev.key === 'ArrowUp' ? -1 : 1)
        return true
      }
      if ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === 'k') {
        setLink()
        return true
      }
      return false
    },
  },
})

// ---------- moving blocks ----------

const CONTAINERS = new Set(['doc', 'column', 'callout', 'blockquote', 'section'])

function blockAtSelection() {
  const sel = editor.state.selection
  if (sel instanceof NodeSelection) {
    const $pos = editor.state.doc.resolve(sel.from)
    return { node: sel.node, pos: sel.from, parent: $pos.parent, index: $pos.index() }
  }
  const $from = sel.$from
  for (let d = $from.depth; d >= 1; d--) {
    if (CONTAINERS.has($from.node(d - 1).type.name)) {
      return { node: $from.node(d), pos: $from.before(d), parent: $from.node(d - 1), index: $from.index(d - 1) }
    }
  }
  return null
}

function moveBlock(dir) {
  const b = blockAtSelection()
  if (!b) return
  const { node, pos, parent, index } = b
  const tr = editor.state.tr
  let target
  if (dir < 0) {
    if (index === 0) return
    target = pos - parent.child(index - 1).nodeSize
    tr.delete(pos, pos + node.nodeSize).insert(target, node)
  } else {
    if (index >= parent.childCount - 1) return
    const next = parent.child(index + 1)
    tr.delete(pos, pos + node.nodeSize).insert(pos + next.nodeSize, node)
    target = pos + next.nodeSize
  }
  if (node.isAtom) tr.setSelection(NodeSelection.create(tr.doc, target))
  else tr.setSelection(TextSelection.near(tr.doc.resolve(target + 1)))
  editor.view.dispatch(tr.scrollIntoView())
  editor.commands.focus()
}

function deleteBlock() {
  const b = blockAtSelection()
  if (!b) return
  editor.view.dispatch(editor.state.tr.delete(b.pos, b.pos + b.node.nodeSize))
}

// ---------- slash menu ----------

const slash = { open: false, items: [], index: 0, from: 0, to: 0 }
const slashBox = el('div', { class: 'slash', role: 'listbox', hidden: true })
document.body.append(slashBox)

function slashCheck() {
  const { state } = editor
  const sel = state.selection
  if (mode === 'read' || !sel.empty || sel.$from.parent.type.name !== 'paragraph') return closeSlash()
  const text = sel.$from.parent.textContent
  if (!text.startsWith('/') || sel.$from.parentOffset !== text.length || text.length > 24 || /\s/.test(text)) return closeSlash()
  const q = text.slice(1).toLowerCase()
  slash.items = BLOCKS.filter(b => (b.label + ' ' + b.hint).toLowerCase().includes(q))
  if (!slash.items.length) return closeSlash()
  slash.open = true
  slash.index = Math.min(slash.index, slash.items.length - 1)
  slash.from = sel.$from.start()
  slash.to = sel.from
  const c = editor.view.coordsAtPos(sel.from)
  slashBox.style.left = c.left + window.scrollX + 'px'
  slashBox.style.top = c.bottom + window.scrollY + 4 + 'px'
  slashBox.replaceChildren(...slash.items.map((b, i) => el('div', {
    class: 'slash__item' + (i === slash.index ? ' is-on' : ''), role: 'option',
    onmousedown: ev => { ev.preventDefault(); pickSlash(i) },
  }, b.label)))
  slashBox.hidden = false
}

function closeSlash() {
  slash.open = false
  slash.index = 0
  slashBox.hidden = true
}

function pickSlash(i) {
  const b = slash.items[i]
  editor.chain().focus().deleteRange({ from: slash.from, to: slash.to }).run()
  closeSlash()
  runBlock(b)
}

function slashKey(ev) {
  if (!slash.open) return false
  if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
    slash.index = (slash.index + (ev.key === 'ArrowDown' ? 1 : -1) + slash.items.length) % slash.items.length
    slashCheck()
    return true
  }
  if (ev.key === 'Enter' || ev.key === 'Tab') {
    pickSlash(slash.index)
    return true
  }
  if (ev.key === 'Escape') {
    closeSlash()
    return true
  }
  return false
}

// ---------- block settings ----------

const settingsBox = $('#block-settings')

function nodeTarget() {
  const sel = editor.state.selection
  if (sel instanceof NodeSelection) return { node: sel.node, pos: sel.from }
  const $from = sel.$from
  for (let d = $from.depth; d >= 1; d--) {
    const n = $from.node(d)
    if (SETTINGS[n.type.name]) return { node: n, pos: $from.before(d) }
  }
  return null
}

function setAttrs(pos, attrs) {
  const node = editor.state.doc.nodeAt(pos)
  if (!node) return
  editor.view.dispatch(editor.state.tr.setNodeMarkup(pos, undefined, { ...node.attrs, ...attrs }))
}

function setProps(pos, patch) {
  const node = editor.state.doc.nodeAt(pos)
  if (!node) return
  const props = { ...(node.attrs.props || {}) }
  for (const [k, v] of Object.entries(patch)) {
    if (v === '' || v === null || v === undefined) delete props[k]
    else props[k] = v
  }
  if (node.type.name === 'sheafImage' && props.alt === undefined) props.alt = ''
  setAttrs(pos, { props })
}

const num = v => (v === '' ? null : Number(v))

function field(label, input, help) {
  return el('label', { class: 'field' }, el('span', {}, label), input, help ? el('small', {}, help) : null)
}

function input(value, onchange, attrs = {}) {
  return el('input', { value: value ?? '', ...attrs, onchange: ev => onchange(ev.target.type === 'checkbox' ? ev.target.checked : ev.target.value) })
}

function select(value, options, onchange) {
  return el('select', { onchange: ev => onchange(ev.target.value) }, options.map(o => {
    const [v, l] = Array.isArray(o) ? o : [o, o]
    return el('option', { value: v, selected: String(value ?? '') === String(v) }, l)
  }))
}

const SETTINGS = {
  sheafImage: (n, pos) => {
    const p = n.attrs.props || {}
    const up = patch => setProps(pos, patch)
    return [
      el('div', { class: 'row' }, el('button', { type: 'button', class: 'btn btn--small', onclick: () => pickMedia(m => up({ src: m.path, alt: p.alt || m.alt || '', width: m.width || null, height: m.height || null, media_id: String(m.id) })) }, 'Replace image…')),
      field('Alt text', input(p.alt, v => up({ alt: v }), { maxlength: 500 }), 'Describe the image. Leave empty only for decoration.'),
      field('Caption', input(p.caption, v => up({ caption: v }))),
      field('Link', input(p.href, v => up({ href: v }), { placeholder: '/page/ or https://…' })),
      field('Width', input(p.width, v => up({ width: num(v) }), { type: 'number', min: 1 })),
      field('Height', input(p.height, v => up({ height: num(v) }), { type: 'number', min: 1 })),
      field('Load first (above the fold)', input(undefined, v => up({ priority: v || null }), { type: 'checkbox', checked: !!p.priority })),
      field('Source', input(p.src, v => up({ src: v }))),
    ]
  },
  sheafButton: (n, pos) => {
    const p = n.attrs.props || {}
    const up = patch => setProps(pos, patch)
    return [
      field('Label', input(p.label, v => up({ label: v }), { maxlength: 120 })),
      field('Link', input(p.href, v => up({ href: v }))),
      field('Style', select(p.variant || 'primary', ['primary', 'secondary'], v => up({ variant: v }))),
    ]
  },
  embed: (n, pos) => {
    const p = n.attrs.props || {}
    const up = patch => setProps(pos, patch)
    return [field('URL', input(p.url, v => up({ url: v }), { placeholder: 'https://' })), field('Title', input(p.title, v => up({ title: v })))]
  },
  htmlBlock: (n, pos) => {
    const p = n.attrs.props || {}
    const ta = el('textarea', { rows: 12, class: 'mono', spellcheck: 'false' })
    ta.value = p.html || ''
    ta.addEventListener('change', () => setProps(pos, { html: ta.value }))
    return [field('HTML (sanitized when shown)', ta, p.source ? 'Imported from ' + p.source : null)]
  },
  rawBlock: n => {
    const pre = el('pre', { class: 'mono small' })
    pre.textContent = JSON.stringify(n.attrs.block, null, 2)
    return [pre]
  },
  section: (n, pos) => {
    const p = n.attrs.props || {}
    const spec = (cfg.sections || []).find(s => s.kind === p.kind)
    const ta = el('textarea', { rows: 8, class: 'mono', spellcheck: 'false' })
    ta.value = JSON.stringify(p.data || {}, null, 2)
    const err = el('small', { class: 'error' })
    ta.addEventListener('change', () => {
      try { setProps(pos, { data: JSON.parse(ta.value || '{}') }); err.textContent = '' } catch (e) { err.textContent = 'Not valid JSON: ' + e.message }
    })
    return [
      field('Kind', select(p.kind, (cfg.sections || []).map(s => s.kind).concat(p.kind && !spec ? [p.kind] : []), v => setProps(pos, { kind: v }))),
      spec && spec.variants && spec.variants.length ? field('Variant', select(p.variant, spec.variants, v => setProps(pos, { variant: v }))) : null,
      field('Data (JSON)', ta, spec && spec.description),
      err,
    ]
  },
  callout: (n, pos) => [
    field('Tone', select(n.attrs.tone, ['info', 'tip', 'warning', 'danger'], v => setAttrs(pos, { tone: v }))),
    field('Title', input(n.attrs.title, v => setAttrs(pos, { title: v || null }))),
  ],
  heading: (n, pos) => [
    field('Level', select(n.attrs.level, [[2, 'H2'], [3, 'H3'], [4, 'H4'], [5, 'H5'], [6, 'H6'], [1, 'H1 (avoid: the title is the H1)']], v => setAttrs(pos, { level: Number(v) }))),
    field('Anchor', input(n.attrs.anchor, v => setAttrs(pos, { anchor: v || null }), { pattern: '[a-z0-9][a-z0-9-]*' }), 'Optional; generated from the text when empty.'),
  ],
  paragraph: (n, pos) => [field('Align', select(n.attrs.align || '', [['', 'Default'], 'left', 'center', 'right'], v => setAttrs(pos, { align: v || null })))],
  codeBlock: (n, pos) => [field('Language', input(n.attrs.language, v => setAttrs(pos, { language: v || null })))],
  blockquote: (n, pos) => [field('Cite', input(n.attrs.cite, v => setAttrs(pos, { cite: v || null })))],
  orderedList: (n, pos) => [field('Start at', input(n.attrs.start, v => setAttrs(pos, { start: Number(v) || 1 }), { type: 'number', min: 1 }))],
  table: (n, pos) => [
    field('Caption', input(n.attrs.caption, v => setAttrs(pos, { caption: v || null }))),
    el('div', { class: 'row' },
      el('button', { type: 'button', class: 'btn btn--small', onclick: () => editor.chain().focus().addRowAfter().run() }, '+ Row'),
      el('button', { type: 'button', class: 'btn btn--small', onclick: () => editor.chain().focus().addColumnAfter().run() }, '+ Column'),
      el('button', { type: 'button', class: 'btn btn--small', onclick: () => editor.chain().focus().deleteRow().run() }, '− Row'),
      el('button', { type: 'button', class: 'btn btn--small', onclick: () => editor.chain().focus().deleteColumn().run() }, '− Column'),
      el('button', { type: 'button', class: 'btn btn--small', onclick: () => editor.chain().focus().toggleHeaderRow().run() }, 'Header row'),
    ),
  ],
  columns: (n, pos) => [
    field('Layout', select(n.attrs.layout || '', [['', 'Equal'], '1:1', '1:2', '2:1', '1:1:1', '1:1:1:1'], v => setAttrs(pos, { layout: v || null })), 'Pick a layout with as many parts as columns.'),
    el('div', { class: 'row' },
      el('button', { type: 'button', class: 'btn btn--small', onclick: () => { const node = editor.state.doc.nodeAt(pos); if (node && node.childCount < 4) editor.view.dispatch(editor.state.tr.insert(pos + node.nodeSize - 1, editor.schema.nodeFromJSON(col()))) } }, '+ Column'),
    ),
  ],
}

function renderSettings() {
  if (!settingsBox) return
  const t = nodeTarget()
  const title = $('#block-settings-title')
  if (!t || mode === 'read') {
    settingsBox.replaceChildren(el('p', { class: 'muted' }, 'Select a block to see its settings.'))
    if (title) title.textContent = 'Block'
    return
  }
  if (title) title.textContent = 'Block: ' + t.node.type.name.replace(/^sheaf/, '').toLowerCase()
  settingsBox.replaceChildren(
    ...SETTINGS[t.node.type.name](t.node, t.pos).filter(Boolean),
    el('div', { class: 'row' },
      el('button', { type: 'button', class: 'btn btn--small btn--ghost', onclick: () => moveBlock(-1) }, 'Move up'),
      el('button', { type: 'button', class: 'btn btn--small btn--ghost', onclick: () => moveBlock(1) }, 'Move down'),
      el('button', { type: 'button', class: 'btn btn--small btn--danger', onclick: deleteBlock }, 'Delete block'),
    ),
  )
}
renderSettings()

// The block id under the cursor, for internal notes.
window.sheafSelectedBlock = () => {
  const b = blockAtSelection()
  return b && b.node.attrs ? b.node.attrs.id || '' : ''
}

window.sheafFocusBlock = id => {
  let found = null
  editor.state.doc.descendants((n, pos) => {
    if (found !== null) return false
    if (n.attrs && n.attrs.id === id) { found = pos; return false }
    return true
  })
  if (found === null) return
  const node = editor.state.doc.nodeAt(found)
  const tr = editor.state.tr.setSelection(node.isAtom ? NodeSelection.create(editor.state.doc, found) : TextSelection.near(editor.state.doc.resolve(found + 1)))
  editor.view.dispatch(tr.scrollIntoView())
  editor.commands.focus()
}

document.body.addEventListener('notesChanged', ev => {
  const ids = (ev.detail && ev.detail.blocks) || []
  editor.storage.noteMarks.ids = new Set(ids)
  editor.view.dispatch(editor.state.tr.setMeta('noteMarks', true))
})

// ---------- media picker ----------

function pickMedia(onPick) {
  const dlg = el('dialog', { class: 'picker' })
  const grid = el('div', { class: 'picker__grid' })
  const q = el('input', { type: 'search', placeholder: 'Search media', 'aria-label': 'Search media' })
  const file = el('input', { type: 'file', accept: 'image/*' })
  const note = el('small', { class: 'muted' })
  async function load() {
    const res = await fetch(cfg.base + '/media/pick?q=' + encodeURIComponent(q.value), { headers: { Accept: 'application/json' }, credentials: 'same-origin' })
    const list = await res.json()
    grid.replaceChildren(...list.map(m => el('button', { type: 'button', class: 'picker__item', title: m.path, onclick: () => { dlg.close(); dlg.remove(); onPick(m) } },
      el('img', { src: m.path, alt: m.alt || '', loading: 'lazy' }), el('span', {}, m.path.split('/').pop()))))
    if (!list.length) grid.replaceChildren(el('p', { class: 'muted' }, 'No media found.'))
  }
  let t = null
  q.addEventListener('input', () => { clearTimeout(t); t = setTimeout(load, 250) })
  file.addEventListener('change', async () => {
    if (!file.files.length) return
    const fd = new FormData()
    fd.append('file', file.files[0])
    note.textContent = 'Uploading…'
    const r = await api('/media/upload', fd)
    if (r.error) { note.textContent = r.error; return }
    note.textContent = ''
    dlg.close()
    dlg.remove()
    onPick(r)
  })
  dlg.append(
    el('div', { class: 'picker__head' }, el('strong', {}, 'Choose an image'), q,
      cfg.can_upload ? el('label', { class: 'btn btn--small' }, 'Upload…', file) : null,
      el('button', { type: 'button', class: 'btn btn--small btn--ghost', onclick: () => { dlg.close(); dlg.remove() } }, 'Close')),
    note, grid)
  document.body.append(dlg)
  dlg.showModal()
  load()
}
window.sheafPickMedia = pickMedia

for (const b of $$('[data-pick-into]')) {
  b.addEventListener('click', () => pickMedia(m => {
    const target = metaForm.elements[b.dataset.pickInto]
    target.value = m.path
    target.dispatchEvent(new Event('input', { bubbles: true }))
    const prev = $('#' + b.dataset.pickInto + '-preview')
    if (prev) prev.src = m.path
  }))
}

// ---------- presence ----------

async function ping() {
  try {
    const r = await api('/entries/' + cfg.id + '/presence', { mode })
    const box = $('#presence')
    if (!box || r.error) return
    const others = r.others || []
    box.replaceChildren(...others.map(o => el('span', { class: 'chip', title: o.mode === 'edit' ? 'editing' : o.mode }, o.name + (o.mode === 'edit' ? ' (editing)' : o.mode === 'suggest' ? ' (suggesting)' : ' (viewing)'))))
    if (r.taken_over_by && mode === 'edit') {
      mode = 'read'
      editor.setEditable(false)
      const bar = $('#notice')
      bar.hidden = false
      bar.replaceChildren(r.taken_over_by + ' took over editing. This page is now read-only; reload to continue. Unsaved changes are kept in this browser.')
    }
  } catch {}
}
if (cfg.presence) {
  ping()
  setInterval(ping, 20000)
}

// ---------- SEO panel ----------

let seoTimer = null
function refreshSEO() {
  clearTimeout(seoTimer)
  seoTimer = setTimeout(() => {
    const box = $('#seo-checks')
    if (!box) return
    const m = readMeta()
    const r = seoChecks({ doc: currentDoc(), meta: m, siteTitle: cfg.site_title, permalink: cfg.permalink, origin: cfg.origin, type: cfg.type })
    $('#serp-title').textContent = r.serp.title
    $('#serp-url').textContent = r.serp.url
    $('#serp-desc').textContent = r.serp.description
    for (const [id, n, lo, hi] of [['seo-title-count', r.serp.titleLen, 30, 60], ['seo-desc-count', r.serp.descLen, 70, 160]]) {
      const c = $('#' + id)
      if (c) { c.textContent = n + ' chars'; c.dataset.ok = n >= lo && n <= hi ? '1' : '0' }
    }
    box.replaceChildren(...r.checks.map(c => el('li', { 'data-ok': c.ok ? '1' : '0' }, (c.ok ? '✓ ' : '! ') + c.text)))
    const score = $('#seo-score')
    if (score) score.textContent = r.checks.filter(c => c.ok).length + '/' + r.checks.length
  }, 300)
}
refreshSEO()
status(mode === 'read' ? 'Read-only' : 'Saved (v' + version + ')', 'ok')
ready = true
