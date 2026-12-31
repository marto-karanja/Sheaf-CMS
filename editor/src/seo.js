// Live SEO checks for the editor sidebar. Pure: tested with node --test.

function textOf(runs) {
  return (runs || []).map(r => r.text).join('')
}

function walk(blocks, fn) {
  for (const b of blocks || []) {
    fn(b)
    walk(b.children, fn)
  }
}

export function seoChecks({ doc, meta, siteTitle = '', permalink = '', origin = '', type = 'post' }) {
  const title = meta.seo.title || (meta.title + (siteTitle ? ' – ' + siteTitle : ''))
  let words = 0
  let firstPara = ''
  const headings = []
  let imgs = 0
  let noAlt = 0
  let internal = 0
  let external = 0
  let h1 = 0
  let allText = ''
  walk(doc.blocks, b => {
    const t = textOf(b.content)
    if (t) {
      words += t.split(/\s+/).filter(Boolean).length
      allText += ' ' + t
    }
    if (b.type === 'paragraph' && !firstPara && t.trim()) firstPara = t
    if (b.type === 'heading') {
      headings.push({ level: (b.props && b.props.level) || 2, text: t })
      if (b.props && b.props.level === 1) h1++
    }
    if (b.type === 'image') {
      imgs++
      if (!b.props || !b.props.alt) noAlt++
    }
    for (const r of b.content || []) {
      if (!r.href) continue
      if (r.href.startsWith('/') || r.href.startsWith('#') || (origin && r.href.startsWith(origin))) internal++
      else if (/^https?:/.test(r.href)) external++
    }
  })
  const description = meta.seo.description || meta.excerpt || firstPara.slice(0, 160)
  const kw = (meta.fields && meta.fields.focus_keyword || '').trim().toLowerCase()
  const has = s => kw && String(s || '').toLowerCase().includes(kw)
  const checks = []
  const add = (ok, text) => checks.push({ ok: !!ok, text })
  add(title.length >= 30 && title.length <= 60, `SEO title is ${title.length} characters (aim for 30–60)`)
  add(description.length >= 70 && description.length <= 160, `Meta description is ${description.length} characters (aim for 70–160)`)
  if (!meta.seo.description) add(false, 'No meta description: search engines will pick text from the page')
  if (kw) {
    add(has(title), 'Focus keyword in the SEO title')
    add(has(description), 'Focus keyword in the meta description')
    add(has(meta.slug.replace(/-/g, ' ')) || has(meta.slug), 'Focus keyword in the URL slug')
    add(has(firstPara), 'Focus keyword in the first paragraph')
    add(headings.some(h => h.level === 2 && has(h.text)), 'Focus keyword in an H2 heading')
    const count = kw ? allText.toLowerCase().split(kw).length - 1 : 0
    const density = words ? (count * kw.split(/\s+/).length * 100) / words : 0
    add(density >= 0.3 && density <= 3, `Keyword density ${density.toFixed(1)}% (${count} uses)`)
  } else {
    add(false, 'Set a focus keyword to check its placement')
  }
  if (type === 'post') add(words >= 300, `${words} words (aim for at least 300)`)
  add(h1 === 0, h1 ? 'The body has an H1; the title is already the H1' : 'No extra H1 in the body')
  let skipped = false
  let prev = 1
  for (const h of headings) {
    if (h.level > prev + 1) skipped = true
    prev = h.level
  }
  add(!skipped, skipped ? 'Heading levels skip (e.g. H2 → H4)' : 'Heading levels are in order')
  add(noAlt === 0, noAlt ? `${noAlt} of ${imgs} images have no alt text` : `All ${imgs} images have alt text`)
  add(internal > 0, `${internal} internal links`)
  add(!meta.seo.robots.includes('noindex'), meta.seo.robots.includes('noindex') ? 'Page is set to noindex' : 'Page can be indexed')
  return {
    serp: { title, titleLen: title.length, url: permalink, description, descLen: description.length },
    checks,
    words,
  }
}
