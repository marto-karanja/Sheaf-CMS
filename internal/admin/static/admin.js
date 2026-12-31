// sheaf admin behaviours. No inline handlers (the CSP forbids them): everything
// is wired here by data attributes, and re-wired after htmx swaps.
(function () {
  'use strict'
  var $$ = function (sel, root) { return Array.prototype.slice.call((root || document).querySelectorAll(sel)) }

  // Confirm before destructive buttons and links. Capture phase, so it runs
  // before htmx and before the editor's workflow submit handlers.
  document.addEventListener('click', function (ev) {
    var t = ev.target.closest && ev.target.closest('[data-confirm]')
    if (t && !window.confirm(t.getAttribute('data-confirm'))) {
      ev.preventDefault()
      ev.stopImmediatePropagation()
    }
  }, true)

  // Select-all checkboxes: data-select-all="ids" toggles every [name=ids].
  document.addEventListener('change', function (ev) {
    var t = ev.target
    if (t.matches && t.matches('[data-select-all]')) {
      var name = t.getAttribute('data-select-all')
      $$('input[type=checkbox][name="' + name + '"]').forEach(function (c) { c.checked = t.checked })
    }
    // Colour pickers mirror into their text field.
    if (t.matches && t.matches('[data-color-for]')) {
      var f = document.querySelector('[name="' + t.getAttribute('data-color-for') + '"]')
      if (f) f.value = t.value
    }
  })

  // Tabs: [data-tabs] holds [role=tab] buttons with aria-controls.
  function selectTab(box, tab) {
    $$('[role=tab]', box).forEach(function (b) {
      var on = b === tab
      b.setAttribute('aria-selected', on ? 'true' : 'false')
      var panel = document.getElementById(b.getAttribute('aria-controls'))
      if (panel) panel.hidden = !on
    })
  }
  document.addEventListener('click', function (ev) {
    var tab = ev.target.closest && ev.target.closest('[data-tabs] [role=tab]')
    if (tab) selectTab(tab.closest('[data-tabs]'), tab)
  })
  window.sheafTab = function (panelId) {
    var tab = document.querySelector('[data-tabs] [role=tab][aria-controls="' + panelId + '"]')
    if (tab) selectTab(tab.closest('[data-tabs]'), tab)
  }

  // The editor's meta form is read by script; Enter must not submit it.
  document.addEventListener('submit', function (ev) {
    if (ev.target.id === 'meta') ev.preventDefault()
  })

  // Note forms attach the block under the cursor.
  document.addEventListener('htmx:configRequest', function (ev) {
    var form = ev.detail.elt
    if (!form || !form.matches || !form.matches('[data-note-form]')) return
    var attach = form.querySelector('[name=attach]')
    var id = attach && attach.checked && window.sheafSelectedBlock ? window.sheafSelectedBlock() : ''
    ev.detail.parameters.block_id = id || ''
  })

  // "show block" links in notes.
  document.addEventListener('click', function (ev) {
    var b = ev.target.closest && ev.target.closest('[data-focus-block]')
    if (b && window.sheafFocusBlock) window.sheafFocusBlock(b.getAttribute('data-focus-block'))
  })

  // Copy buttons next to read-only inputs.
  document.addEventListener('click', function (ev) {
    var b = ev.target.closest && ev.target.closest('[data-copy-btn]')
    if (!b) return
    var input = b.parentElement.querySelector('[data-copy]')
    if (!input) return
    input.select()
    var done = function () { b.textContent = 'Copied' }
    if (navigator.clipboard) navigator.clipboard.writeText(input.value).then(done, function () { document.execCommand('copy'); done() })
    else { document.execCommand('copy'); done() }
  })

  // Media picker buttons outside the editor fall back to a path prompt.
  document.addEventListener('click', function (ev) {
    var b = ev.target.closest && ev.target.closest('[data-pick-into]')
    if (!b || window.sheafPickMedia) return
    var f = document.querySelector('[name="' + b.getAttribute('data-pick-into') + '"]')
    var v = f && window.prompt('Image path', f.value)
    if (f && v !== null) f.value = v
  })

  // htmx error responses show in the flash area instead of failing silently.
  document.addEventListener('htmx:responseError', function (ev) {
    var flash = document.getElementById('flash')
    if (!flash) return
    var msg = 'Request failed (' + ev.detail.xhr.status + ')'
    try {
      var j = JSON.parse(ev.detail.xhr.responseText)
      if (j && j.error) msg = j.error
    } catch (e) {
      var t = (ev.detail.xhr.responseText || '').replace(/<[^>]*>/g, ' ').replace(/\s+/g, ' ').trim()
      if (t && t.length < 300) msg = t
    }
    var d = document.createElement('div')
    d.className = 'flash flash--error'
    d.setAttribute('role', 'alert')
    d.textContent = msg
    flash.replaceChildren(d)
  })

  // Drop ?msg= from the address bar so a reload does not repeat it.
  if (window.history.replaceState && /[?&]msg=/.test(location.search)) {
    var u = new URL(location.href)
    u.searchParams.delete('msg')
    history.replaceState(null, '', u.pathname + (u.search || '') + u.hash)
  }
})()
