// TipTap nodes for sheaf block types that have no TipTap equivalent, plus the
// extension that keeps every block's id unique.
import { Node, Extension, mergeAttributes } from '@tiptap/core'
import { Plugin, PluginKey } from '@tiptap/pm/state'
import { Decoration, DecorationSet } from '@tiptap/pm/view'
import { newId } from './convert.js'

export const ID_TYPES = ['paragraph', 'heading', 'bulletList', 'orderedList', 'listItem', 'blockquote', 'codeBlock',
  'horizontalRule', 'table', 'callout', 'columns', 'column', 'section', 'sheafImage', 'sheafButton', 'htmlBlock', 'embed', 'rawBlock']

// Children of these hold no block of their own (list item text, table cells).
const NO_ID_PARENTS = new Set(['listItem', 'tableCell', 'tableHeader'])

export const BlockIds = Extension.create({
  name: 'blockIds',
  addGlobalAttributes() {
    return [
      { types: ID_TYPES, attributes: { id: { default: null, keepOnSplit: false, parseHTML: el => el.getAttribute('data-id'), renderHTML: a => (a.id ? { 'data-id': a.id } : {}) } } },
      { types: ['paragraph'], attributes: { align: { default: null, renderHTML: a => (a.align ? { style: 'text-align:' + a.align } : {}) } } },
      { types: ['heading'], attributes: { anchor: { default: null, renderHTML: () => ({}) } } },
      { types: ['listItem'], attributes: { checked: { default: null, renderHTML: a => (a.checked != null ? { 'data-checked': String(a.checked) } : {}) } } },
      { types: ['blockquote'], attributes: { cite: { default: null, renderHTML: a => (a.cite ? { 'data-cite': a.cite } : {}) } } },
      { types: ['table'], attributes: { caption: { default: null, renderHTML: a => (a.caption ? { 'data-caption': a.caption } : {}) } } },
    ]
  },
  addProseMirrorPlugins() {
    return [new Plugin({
      key: new PluginKey('blockIds'),
      appendTransaction(trs, _old, state) {
        if (!trs.some(t => t.docChanged)) return null
        const seen = new Set()
        let tr = null
        state.doc.descendants((node, pos, parent) => {
          if (!('id' in node.attrs)) return true
          if (parent && NO_ID_PARENTS.has(parent.type.name) && node.type.name === 'paragraph') return true
          const id = node.attrs.id
          if (!id || seen.has(id)) {
            const fresh = newId()
            tr = tr || state.tr
            tr.setNodeMarkup(pos, undefined, { ...node.attrs, id: fresh })
            seen.add(fresh)
          } else {
            seen.add(id)
          }
          return true
        })
        return tr
      },
    })]
  },
})

// Highlights blocks that have open internal notes.
export const NoteMarks = Extension.create({
  name: 'noteMarks',
  addStorage() {
    return { ids: new Set() }
  },
  addProseMirrorPlugins() {
    const storage = this.storage
    return [new Plugin({
      key: new PluginKey('noteMarks'),
      props: {
        decorations(state) {
          if (!storage.ids.size) return null
          const decos = []
          state.doc.descendants((node, pos) => {
            if (node.attrs && storage.ids.has(node.attrs.id)) {
              decos.push(Decoration.node(pos, pos + node.nodeSize, { class: 'has-note' }))
            }
          })
          return DecorationSet.create(state.doc, decos)
        },
      },
    })]
  },
})

export const Callout = Node.create({
  name: 'callout',
  group: 'block',
  content: 'block+',
  defining: true,
  addAttributes() {
    return { tone: { default: 'info' }, title: { default: null } }
  },
  parseHTML() {
    return [{ tag: 'aside[data-callout]' }]
  },
  renderHTML({ node, HTMLAttributes }) {
    return ['aside', mergeAttributes(HTMLAttributes, { 'data-callout': '', class: 'ed-callout ed-callout--' + node.attrs.tone, 'data-title': node.attrs.title || '' }), 0]
  },
})

export const Columns = Node.create({
  name: 'columns',
  group: 'block',
  content: 'column+',
  isolating: true,
  addAttributes() {
    return { layout: { default: null } }
  },
  parseHTML() {
    return [{ tag: 'div[data-columns]' }]
  },
  renderHTML({ node, HTMLAttributes }) {
    return ['div', mergeAttributes(HTMLAttributes, { 'data-columns': '', class: 'ed-cols', 'data-layout': node.attrs.layout || '' }), 0]
  },
})

export const Column = Node.create({
  name: 'column',
  content: 'block+',
  isolating: true,
  parseHTML() {
    return [{ tag: 'div[data-column]' }]
  },
  renderHTML({ HTMLAttributes }) {
    return ['div', mergeAttributes(HTMLAttributes, { 'data-column': '', class: 'ed-col' }), 0]
  },
})

export const Section = Node.create({
  name: 'section',
  group: 'block',
  content: 'block*',
  isolating: true,
  addAttributes() {
    return { props: { default: {}, renderHTML: () => ({}) } }
  },
  parseHTML() {
    return [{ tag: 'section[data-section]' }]
  },
  renderHTML({ node, HTMLAttributes }) {
    const p = node.attrs.props || {}
    return ['section', mergeAttributes(HTMLAttributes, { 'data-section': '', class: 'ed-section', 'data-label': 'Section: ' + (p.kind || '?') + (p.variant ? ' · ' + p.variant : '') }), 0]
  },
})

// atom builds a non-editable block whose props are edited in the sidebar.
function atom(name, tag, view) {
  return Node.create({
    name,
    group: 'block',
    atom: true,
    selectable: true,
    draggable: true,
    addAttributes() {
      return {
        props: { default: {}, renderHTML: () => ({}) },
        block: { default: null, renderHTML: () => ({}) },
      }
    },
    parseHTML() {
      return [{ tag: tag + '[data-atom="' + name + '"]' }]
    },
    renderHTML({ HTMLAttributes }) {
      return [tag, mergeAttributes(HTMLAttributes, { 'data-atom': name })]
    },
    addNodeView() {
      return ({ node }) => {
        const dom = document.createElement('div')
        dom.className = 'ed-atom ed-atom--' + name
        dom.contentEditable = 'false'
        view(dom, node)
        return {
          dom,
          update(next) {
            if (next.type.name !== name) return false
            dom.textContent = ''
            view(dom, next)
            return true
          },
        }
      }
    },
  })
}

function el(tag, cls, text) {
  const e = document.createElement(tag)
  if (cls) e.className = cls
  if (text != null) e.textContent = text
  return e
}

export const SheafImage = atom('sheafImage', 'figure', (dom, node) => {
  const p = node.attrs.props || {}
  const img = el('img')
  if (p.src) img.src = p.src
  img.alt = p.alt || ''
  img.loading = 'lazy'
  dom.append(img)
  if (p.caption) dom.append(el('div', 'ed-caption', p.caption))
  if (!p.alt) dom.append(el('div', 'ed-warn', 'No alt text'))
})

export const SheafButton = atom('sheafButton', 'div', (dom, node) => {
  const p = node.attrs.props || {}
  dom.append(el('span', 'ed-btn ed-btn--' + (p.variant || 'primary'), p.label || 'Button'))
  dom.append(el('span', 'ed-muted', ' → ' + (p.href || '')))
})

export const Embed = atom('embed', 'div', (dom, node) => {
  const p = node.attrs.props || {}
  dom.append(el('span', 'ed-tag', 'Embed'))
  dom.append(el('span', null, ' ' + (p.title || p.url || '')))
  if (p.title && p.url) dom.append(el('div', 'ed-muted', p.url))
})

export const HtmlBlock = atom('htmlBlock', 'div', (dom, node) => {
  const p = node.attrs.props || {}
  dom.append(el('span', 'ed-tag', 'HTML' + (p.source ? ' · ' + p.source : '')))
  const tmp = document.createElement('template')
  tmp.innerHTML = p.html || '' // inert: template content never runs scripts or loads images
  const text = (tmp.content.textContent || '').replace(/\s+/g, ' ').trim()
  dom.append(el('div', 'ed-muted ed-clip', text || (p.html || '').slice(0, 200)))
})

export const RawBlock = atom('rawBlock', 'div', (dom, node) => {
  const b = node.attrs.block || {}
  dom.append(el('span', 'ed-tag', 'Block: ' + (b.type || '?')))
  dom.append(el('div', 'ed-muted', 'This block type has no visual editor yet; it is kept unchanged.'))
})
