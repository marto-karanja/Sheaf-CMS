import { test } from 'node:test'
import assert from 'node:assert/strict'
import { docToPM, pmToDoc, canonical, inlineToPM, pmToInline } from '../src/convert.js'

const doc = {
  schema: 1,
  blocks: [
    { id: 'b_h', type: 'heading', props: { level: 2, anchor: 'intro' }, content: [{ text: 'Intro' }] },
    { id: 'b_p', type: 'paragraph', content: [
      { text: 'Plain ' }, { text: 'bold', marks: ['bold'] }, { text: ' and ' },
      { text: 'link', href: '/x/' }, { text: '\nline two', marks: ['italic'] },
      { text: 'H', marks: ['sub'] }, { text: '2', marks: ['bold', 'sup'] },
    ] },
    { id: 'b_l', type: 'list', props: { ordered: true, start: 3 }, children: [
      { id: 'b_li1', type: 'list_item', content: [{ text: 'one' }], children: [
        { id: 'b_l2', type: 'list', children: [{ id: 'b_li2', type: 'list_item', content: [{ text: 'nested' }] }] },
      ] },
      { id: 'b_li3', type: 'list_item', props: { checked: true }, content: [{ text: 'two' }] },
    ] },
    { id: 'b_q', type: 'quote', props: { cite: 'Someone' }, children: [{ id: 'b_qp', type: 'paragraph', content: [{ text: 'quoted' }] }] },
    { id: 'b_c', type: 'code', props: { language: 'go' }, content: [{ text: 'fmt.Println("hi")\nreturn' }] },
    { id: 'b_co', type: 'callout', props: { tone: 'tip', title: 'Note' }, children: [{ id: 'b_cop', type: 'paragraph', content: [{ text: 'tip text' }] }] },
    { id: 'b_i', type: 'image', props: { src: '/wp-content/uploads/a.jpg', alt: 'A', width: 800, height: 600, caption: 'Cap' } },
    { id: 'b_b', type: 'button', props: { label: 'Go', href: '/go/', variant: 'primary' } },
    { id: 'b_d', type: 'divider' },
    { id: 'b_t', type: 'table', props: { header_row: true, caption: 'Prices', rows: [
      [[{ text: 'Name' }], [{ text: 'Price' }]],
      [[{ text: 'A', marks: ['bold'] }], [{ text: '$1' }]],
      [[], [{ text: 'x' }]],
    ] } },
    { id: 'b_cols', type: 'columns', props: { layout: '1:2' }, children: [
      { id: 'b_col1', type: 'column', children: [{ id: 'b_c1p', type: 'paragraph', content: [{ text: 'left' }] }] },
      { id: 'b_col2', type: 'column', children: [{ id: 'b_c2i', type: 'image', props: { src: '/i.png', alt: '' } }] },
    ] },
    { id: 'b_html', type: 'html', props: { html: '<div class="x">raw</div>', source: 'wp:core/html' } },
    { id: 'b_e', type: 'embed', props: { url: 'https://www.youtube.com/watch?v=abc', title: 'Video' } },
    { id: 'b_s', type: 'section', props: { kind: 'faq', variant: 'accordion', data: { title: 'FAQ' } }, children: [
      { id: 'b_sq', type: 'heading', props: { level: 3 }, content: [{ text: 'Q?' }] },
      { id: 'b_sa', type: 'paragraph', content: [{ text: 'A.' }] },
    ] },
    { id: 'b_unknown', type: 'future_thing', props: { a: 1 } },
    { id: 'b_empty', type: 'paragraph' },
  ],
}

test('round trip keeps every block, id, prop and mark', () => {
  const back = pmToDoc(docToPM(doc))
  assert.equal(canonical(back), canonical(doc))
})

test('hard breaks become newlines and back', () => {
  const pm = inlineToPM([{ text: 'a\nb', marks: ['bold'] }])
  assert.deepEqual(pm.map(n => n.type), ['text', 'hardBreak', 'text'])
  assert.deepEqual(pmToInline(pm), [{ text: 'a\nb', marks: ['bold'] }])
})

test('empty document gets one paragraph', () => {
  const pm = docToPM({ schema: 1, blocks: [] })
  assert.equal(pm.content.length, 1)
  assert.equal(pm.content[0].type, 'paragraph')
  assert.ok(pm.content[0].attrs.id.startsWith('b_'))
})

test('list items fold stray paragraphs into their text', () => {
  const pm = { type: 'doc', content: [{ type: 'bulletList', attrs: { id: 'l' }, content: [
    { type: 'listItem', attrs: { id: 'i' }, content: [
      { type: 'paragraph', content: [{ type: 'text', text: 'one' }] },
      { type: 'paragraph', content: [{ type: 'text', text: 'two' }] },
    ] },
  ] }] }
  const d = pmToDoc(pm)
  assert.deepEqual(d.blocks[0].children[0].content, [{ text: 'one\ntwo' }])
})
