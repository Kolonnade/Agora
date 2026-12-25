/* Agora browser script. Everything works without it; this adds live updates,
 * the upload composer and small conveniences.
 *
 * ES5 only, no build step: it must run in Safari 12. No arrow functions, no
 * let/const, no optional chaining, no template literals. fetch, WebSocket,
 * Promise and the clipboard are feature-tested before use.
 */
(function () {
  'use strict';

  var d = document;
  var hasFetch = typeof window.fetch === 'function';

  // ── small helpers ──────────────────────────────────────────────────────
  function $(sel, root) { return (root || d).querySelector(sel); }
  function $$(sel, root) { return (root || d).querySelectorAll(sel); }
  function on(el, ev, fn) { if (el) { el.addEventListener(ev, fn, false); } }
  function each(list, fn) { for (var i = 0; i < list.length; i++) { fn(list[i], i); } }
  function matches(el, sel) {
    var f = el.matches || el.webkitMatchesSelector || el.msMatchesSelector;
    return f ? f.call(el, sel) : false;
  }
  function closest(el, sel) {
    while (el && el.nodeType === 1) {
      if (matches(el, sel)) { return el; }
      el = el.parentNode;
    }
    return null;
  }
  function enc(s) { return encodeURIComponent(s); }
  // layoutHeight is the window's height as the page is laid out: an
  // on-screen keyboard never changes it. (Safari can shrink innerHeight
  // with the keyboard, so innerHeight can't be the reference.)
  function layoutHeight() {
    return d.documentElement.clientHeight || window.innerHeight;
  }
  // visibleHeight is the part of the window not covered by an on-screen
  // keyboard.
  function visibleHeight() {
    var v = window.visualViewport, full = layoutHeight();
    if (!v || (v.scale || 1) > 1.01) { return full; }
    return Math.min(full, Math.round(v.height));
  }

  // The app shell never scrolls as a page (its panes do). A #fragment
  // jump, focus or scrollIntoView can still scroll an overflow: hidden
  // page on older browsers and push the whole shell up: put it back.
  //
  // An on-screen keyboard (iOS Safari, Chrome on Android) covers the
  // bottom of the window without making the layout shorter, so the
  // composer would sit behind it. Where visualViewport says what is still
  // visible, body takes exactly that box: its height, and, when Safari has
  // panned the visible area down instead of scrolling the page, its offset.
  // Pinch zoom also shrinks visualViewport; zoomed in, nothing is fitted.
  if (d.body && d.body.classList && d.body.classList.contains('app')) {
    var vv = window.visualViewport;
    var typing = function () {
      var a = d.activeElement;
      return !!a && (a.tagName === 'TEXTAREA' || a.tagName === 'INPUT' || a.isContentEditable);
    };
    var unshift = function () {
      // Without visualViewport (Safari 12) the browser's own scroll is the
      // only way to bring a focused field above the keyboard: allow it.
      if (!vv && typing()) { return; }
      var se = d.scrollingElement || d.documentElement;
      if (se.scrollTop || se.scrollLeft) { se.scrollTop = 0; se.scrollLeft = 0; }
    };
    var fit = function () {
      unshift();
      var h = visibleHeight(), full = layoutHeight();
      var short = h > 0 && h < full - 1;
      var top = short ? Math.max(0, Math.min(full - h, Math.round(vv.offsetTop || 0))) : 0;
      // min-height too: body's min-height: 100% (the full window) would
      // otherwise win over a shorter height.
      d.body.style.height = short ? h + 'px' : '';
      d.body.style.minHeight = short ? '0' : '';
      d.body.style.transform = top ? 'translateY(' + top + 'px)' : '';
    };
    // The keyboard animates in and out; a resize can arrive before it has
    // settled, or not at all. Fit again a few times after focus changes.
    var refit = function () {
      fit();
      window.setTimeout(fit, 120);
      window.setTimeout(fit, 400);
      window.setTimeout(fit, 800);
    };
    window.addEventListener('scroll', vv ? fit : unshift, false);
    window.addEventListener('load', vv ? fit : unshift, false);
    if (vv) {
      vv.addEventListener('resize', fit, false);
      vv.addEventListener('scroll', fit, false);
      d.addEventListener('focusin', refit, false);
      d.addEventListener('focusout', refit, false);
      fit();
    } else {
      // Safari 12: put the shell back once the keyboard closes.
      d.addEventListener('focusout', function () { window.setTimeout(unshift, 0); }, false);
      unshift();
    }
  }
  function attr(el, name) { return el ? (el.getAttribute(name) || '') : ''; }
  function text(el, s) { if (el) { el.textContent = s; } }
  function remove(el) { if (el && el.parentNode) { el.parentNode.removeChild(el); } }
  function plural(n, one, many) { return n === 1 ? '1 ' + one : n + ' ' + many; }

  // applyTheme switches the page's colors when the theme changes elsewhere
  // (another tab, or an agent the person asked). The server renders the
  // same attributes on <html> for the first paint.
  function applyTheme(theme, appearance) {
    var root = d.documentElement;
    if (/^[a-z]+$/.test(theme || '')) { root.setAttribute('data-theme', theme); }
    if (/^(system|light|dark)$/.test(appearance || '')) {
      root.setAttribute('data-appearance', appearance);
      var meta = $('meta[name="color-scheme"]');
      if (meta) { meta.setAttribute('content', appearance === 'system' ? 'light dark' : appearance); }
    }
  }

  function humanSize(n) {
    if (n < 1024) { return n + ' B'; }
    var units = ['KB', 'MB', 'GB', 'TB'];
    var f = n / 1024;
    var i = 0;
    while (f >= 1024 && i < units.length - 1) { f = f / 1024; i++; }
    return (f < 10 ? f.toFixed(1) : Math.round(f)) + ' ' + units[i];
  }

  // nodes parses server-rendered list items into element nodes.
  function nodes(html) {
    var tmp = d.createElement('ol');
    tmp.innerHTML = html;
    var out = [];
    for (var c = tmp.firstChild; c; c = c.nextSibling) {
      if (c.nodeType === 1) { out.push(c); }
    }
    return out;
  }

  // api calls the REST API with the session cookie. cb(err, data, status).
  function api(method, url, body, cb) {
    if (!hasFetch) { cb(new Error('no fetch')); return; }
    var opts = { method: method, credentials: 'same-origin', headers: { 'Accept': 'application/json' } };
    if (body !== undefined && body !== null) {
      opts.headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(body);
    }
    window.fetch(url, opts).then(function (res) {
      var status = res.status;
      if (status === 204) { cb(null, null, status); return; }
      return res.text().then(function (t) {
        var data = null;
        try { data = t ? JSON.parse(t) : null; } catch (e) { data = null; }
        if (status >= 200 && status < 300) { cb(null, data, status); return; }
        var msg = (data && data.error && data.error.message) || ('The request failed (' + status + ').');
        if (status === 401) { msg = 'You are signed out. Reload the page to sign in again; your text stays here until you leave.'; }
        cb(new Error(msg.charAt(0).toUpperCase() + msg.slice(1)), data, status);
      });
    })['catch'](function () {
      cb(new Error('Agora could not be reached. Check the connection and try again.'));
    });
  }

  function getHTML(url, cb) {
    if (!hasFetch) { return; }
    window.fetch(url, { credentials: 'same-origin' }).then(function (res) {
      if (!res.ok) { cb(null); return; }
      return res.text().then(function (t) { cb(t); });
    })['catch'](function () { cb(null); });
  }

  // ── time zone ──────────────────────────────────────────────────────────
  // The server shows times in the zone this cookie names (UTC until set).
  (function () {
    var tz = '';
    try { tz = Intl.DateTimeFormat().resolvedOptions().timeZone || ''; } catch (e) { return; }
    if (!tz) { return; }
    var m = /(?:^|;\s*)tz=([^;]*)/.exec(d.cookie);
    var had = m ? decodeURIComponent(m[1]) : '';
    if (had === tz) { return; }
    d.cookie = 'tz=' + enc(tz) + '; path=/; max-age=31536000; samesite=lax';
    // First visit: reload once so times are right, if the cookie stuck.
    if (!had && tz !== 'UTC' && ($('#shell') || $('time')) && /(?:^|;\s*)tz=/.test(d.cookie) &&
        !$('[aria-invalid="true"]') && !$('#new-key') && !$('#invite-link')) {
      window.location.reload();
    }
  })();

  // ── phone sidebar ──────────────────────────────────────────────────────
  var sidebar = $('#sidebar');
  each($$('[data-open-sidebar]'), function (a) {
    on(a, 'click', function (e) {
      if (!sidebar) { return; }
      e.preventDefault();
      sidebar.className += ' is-open';
    });
  });
  function closeSidebar() {
    if (sidebar) { sidebar.className = sidebar.className.replace(/\s*is-open/g, ''); }
  }
  each($$('[data-close-sidebar]'), function (a) {
    on(a, 'click', function (e) {
      if (sidebar && /is-open/.test(sidebar.className)) { e.preventDefault(); closeSidebar(); }
    });
  });
  on(d, 'keydown', function (e) {
    if (e.key === 'Escape' || e.keyCode === 27) { closeSidebar(); }
  });

  // ── artifact viewer (0092) ─────────────────────────────────────────────
  // The sidebar toggle hides the sidebar so the artifact takes the window
  // (desktop), and remembers it in a cookie, so the page is drawn that way
  // from the start next time. Ctrl/Cmd+\ does the same.
  var sideToggle = $('[data-side-toggle]');
  function setSideHidden(hidden) {
    var shell = $('#shell');
    if (!shell || !sideToggle) { return; }
    if (hidden) { shell.classList.add('is-side-hidden'); } else { shell.classList.remove('is-side-hidden'); }
    var label = hidden ? 'Show the sidebar' : 'Hide the sidebar';
    sideToggle.setAttribute('aria-expanded', hidden ? 'false' : 'true');
    sideToggle.setAttribute('aria-label', label);
    sideToggle.setAttribute('title', label + ' (Ctrl+\\)');
    try {
      d.cookie = 'agora_side=' + (hidden ? 'hidden' : 'shown') + '; path=/; max-age=31536000; samesite=lax';
    } catch (err) {}
  }
  if (sideToggle) {
    on(sideToggle, 'click', function () {
      setSideHidden(attr(sideToggle, 'aria-expanded') === 'true');
    });
    on(d, 'keydown', function (e) {
      if ((e.key === '\\' || e.code === 'Backslash') && (e.metaKey || e.ctrlKey) && !e.altKey && !e.shiftKey) {
        e.preventDefault();
        setSideHidden(attr(sideToggle, 'aria-expanded') === 'true');
      }
    });
  }
  // Share and the menu are <details> panels: a click outside or Escape
  // closes them.
  var pops = $$('details.viewer-pop');
  if (pops.length) {
    on(d, 'click', function (e) {
      each(pops, function (p) {
        if (p.open && !p.contains(e.target)) { p.open = false; }
      });
    });
    on(d, 'keydown', function (e) {
      if (e.key !== 'Escape' && e.keyCode !== 27) { return; }
      each(pops, function (p) {
        if (p.open) {
          p.open = false;
          var s = $('summary', p);
          if (s) { s.focus(); }
        }
      });
    });
  }
  // The share sheet floats over a dimmed page (0269): opening it moves the
  // focus in, and Tab stays in it until it closes.
  var share = $('details[data-share]');
  var sharePanel = share && $('.share-panel', share);
  if (sharePanel) {
    on(share, 'toggle', function () {
      if (share.open && !sharePanel.contains(d.activeElement)) { sharePanel.focus(); }
    });
    on(d, 'keydown', function (e) {
      if (!share.open || (e.key !== 'Tab' && e.keyCode !== 9)) { return; }
      var stops = [];
      each($$('a[href], button, input, select, summary', sharePanel), function (x) {
        if (!x.disabled && x.getClientRects().length) { stops.push(x); }
      });
      if (!stops.length) { return; }
      var first = stops[0], last = stops[stops.length - 1], at = d.activeElement;
      var inside = at !== sharePanel && sharePanel.contains(at);
      if (e.shiftKey && (!inside || at === first)) { e.preventDefault(); last.focus(); }
      else if (!e.shiftKey && (!inside || at === last)) { e.preventDefault(); first.focus(); }
    });
  }
  // The share sheet's close button; without script it is a link
  // to the page with the sheet closed.
  on(d, 'click', function (e) {
    var x = closest(e.target, '[data-share-close]');
    var p = x && closest(x, 'details');
    if (!p) { return; }
    e.preventDefault();
    p.open = false;
    var s = $('summary', p);
    if (s) { s.focus(); }
  });
  // These forms save as soon as a choice is made.
  each($$('form[data-autosubmit]'), function (form) {
    var b = $('[data-autosubmit-button]', form);
    if (b) { b.hidden = true; }
    each($$('input[type="radio"], input[type="checkbox"]', form), function (r) {
      on(r, 'change', function () { form.submit(); });
    });
  });

  // ── search shortcut ────────────────────────────────────────────────────
  // "/" (outside a text field) focuses the search page's own field there;
  // everywhere else it opens the room picker (0122), whose last row
  // searches messages for what was typed. Cmd/Ctrl+K opens the picker too.
  on(d, 'keydown', function (e) {
    var k = e.key || '';
    if (k !== '/' || e.metaKey || e.ctrlKey || e.altKey) { return; }
    var t = e.target;
    if (t && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName))) { return; }
    if (jumpIsOpen()) { return; }
    var box = $('[data-search-page-input]');
    e.preventDefault();
    if (box && box.offsetParent !== null) {
      box.focus();
      if (box.select) { box.select(); }
      return;
    }
    if ($('#room-list-wrap')) { jumpOpen({ focus: true }); return; }
    window.location.href = '/search';
  });

  // ── room picker (0052, 0122) ───────────────────────────────────────────
  // You always choose a room, never a floor: floors are headings, only
  // rooms can be chosen, and opening a room on another floor moves the
  // sidebar to that floor (the server does it, from the room you open).
  // Cmd+K (Apple) or Ctrl+K (elsewhere), "/", the sidebar's search box, the
  // floor's name above the room list and, on a phone, the room's title open
  // it. It lists the rooms from the room list's data-rooms and data-floors
  // (every room on any floor; swapped with the list on a live refresh), so
  // it needs no request. With nothing typed: Waiting (mentions, then
  // unread, from every floor), then each floor with its rooms by name, the
  // shown floor first, then retired rooms. Typing matches room and floor
  // names: a matching floor lists all its rooms. groupRooms and rankRooms
  // in internal/web/jump.go do the same for /jump, the page without
  // script: keep them in step. Recently visited rooms are kept in
  // localStorage and break ties while typing.
  var apple = /Mac|iPhone|iPad|iPod/.test(navigator.platform || navigator.userAgent || '');
  var jumpKeyLabel = apple ? '⌘K' : 'Ctrl+K';
  var RECENT_KEY = 'agora.jump.recent';
  each($$('.jump-btn[data-jump-open]'), function (btn) {
    btn.setAttribute('title', 'Find a room (' + jumpKeyLabel + ')');
    btn.setAttribute('aria-keyshortcuts', apple ? 'Meta+K' : 'Control+K');
  });

  function jumpStore() { try { return window.localStorage || null; } catch (e) { return null; } }
  function jumpRecent() {
    var ls = jumpStore(), list = [];
    try { list = JSON.parse((ls && ls.getItem(RECENT_KEY)) || '[]') || []; } catch (e) { list = []; }
    return Object.prototype.toString.call(list) === '[object Array]' ? list : [];
  }
  (function recordVisit() {
    var cur = attr($('#shell'), 'data-room');
    var ls = jumpStore();
    if (!cur || !ls) { return; }
    var list = jumpRecent(), out = [cur];
    for (var i = 0; i < list.length && out.length < 20; i++) {
      if (list[i] !== cur && typeof list[i] === 'string') { out.push(list[i]); }
    }
    try { ls.setItem(RECENT_KEY, JSON.stringify(out)); } catch (e) {}
  })();

  function jumpFold(s) {
    s = String(s || '');
    if (s.normalize) { s = s.normalize('NFD').replace(/[̀-ͯ]/g, ''); }
    return s.toLowerCase();
  }
  // Match tiers, best first, as in jump.go: prefix, word start, substring,
  // fuzzy (letters in order); 4 is no match.
  function jumpTier(s, q) {
    if (!q || s.indexOf(q) === 0) { return 0; }
    var i = s.indexOf(q);
    if (i >= 0) {
      for (; i >= 0; i = s.indexOf(q, i + 1)) {
        if (i > 0 && /[ \-_.\/:#(\[]/.test(s.charAt(i - 1))) { return 1; }
      }
      return 2;
    }
    var j = 0;
    for (var k = 0; k < s.length && j < q.length; k++) { if (s.charAt(k) === q.charAt(j)) { j++; } }
    return j === q.length ? 3 : 4;
  }
  // liveLink is a room's row in the sidebar, if it has one: the stream
  // bumps its counts there (bump), between live refreshes of data-rooms.
  function liveLink(slug) {
    var found = null;
    each($$('#room-list-wrap a.room-link'), function (a) { if (!found && attr(a, 'data-slug') === slug) { found = a; } });
    return found;
  }
  // pickerData reads the rooms and floors from the room list.
  function pickerData() {
    var wrap = $('#room-list-wrap');
    var rooms = null, fl = null;
    try { rooms = JSON.parse(attr(wrap, 'data-rooms') || 'null'); } catch (e) { rooms = null; }
    try { fl = JSON.parse(attr(wrap, 'data-floors') || 'null'); } catch (e) { fl = null; }
    var out = { rooms: [], floors: (fl && fl.floors) || [], shown: (fl && fl.shown) || '', names: {} };
    each(out.floors, function (f) { out.names[f.id] = f.name; });
    each(rooms || [], function (r) {
      var room = { slug: r.slug, name: r.name, team: r.team || '', retired: !!r.retired,
        href: '/r/' + enc(r.slug), unread: r.unread || 0, mentions: r.mentions || 0,
        current: !!r.current, floor: r.floor || '' };
      var a = liveLink(r.slug);
      if (a && !room.current) {
        room.unread = parseInt(attr(a, 'data-unread'), 10) || 0;
        room.mentions = parseInt(attr(a, 'data-mentions'), 10) || 0;
      }
      out.rooms.push(room);
    });
    return out;
  }
  // jumpRooms is every room, on any floor, for the search box's and the
  // composer's #room suggestions.
  function jumpRooms() { return pickerData().rooms; }
  function jumpRank(rooms, q, recent) {
    q = jumpFold(String(q).replace(/^\s*#?/, '').replace(/^\s+|\s+$/g, ''));
    var pos = {}, out = [];
    for (var i = 0; i < recent.length; i++) { if (!(recent[i] in pos)) { pos[recent[i]] = i; } }
    each(rooms, function (r) {
      r.tier = Math.min(jumpTier(jumpFold(r.name), q), jumpTier(jumpFold(r.slug), q));
      if (r.tier === 4) { return; }
      // The room you're in isn't somewhere to jump to "recently".
      r.recent = (r.slug in pos && !r.current) ? pos[r.slug] : -1;
      r.key = jumpFold(r.name);
      out.push(r);
    });
    out.sort(function (a, b) {
      if (a.tier !== b.tier) { return a.tier - b.tier; }
      if ((a.recent >= 0) !== (b.recent >= 0)) { return a.recent >= 0 ? -1 : 1; }
      if (a.recent !== b.recent) { return a.recent - b.recent; }
      if (a.retired !== b.retired) { return a.retired ? 1 : -1; }
      if ((a.mentions > 0) !== (b.mentions > 0)) { return a.mentions > 0 ? -1 : 1; }
      if ((a.unread > 0) !== (b.unread > 0)) { return a.unread > 0 ? -1 : 1; }
      if (a.current !== b.current) { return a.current ? 1 : -1; }
      return a.key < b.key ? -1 : a.key > b.key ? 1 : 0;
    });
    return out;
  }
  function byName(rs) {
    rs.sort(function (a, b) { var x = jumpFold(a.name), y = jumpFold(b.name); return x < y ? -1 : x > y ? 1 : 0; });
    return rs;
  }
  function byWaiting(rs) {
    rs.sort(function (a, b) {
      if (a.mentions !== b.mentions) { return b.mentions - a.mentions; }
      if (a.unread !== b.unread) { return b.unread - a.unread; }
      var x = jumpFold(a.name), y = jumpFold(b.name);
      return x < y ? -1 : x > y ? 1 : 0;
    });
    return rs;
  }
  // waitingRooms: rooms with mentions, then unread, from every floor, not
  // the one you're in.
  function waitingRooms(data) {
    var out = [];
    each(data.rooms, function (r) { if (!r.retired && !r.current && (r.mentions || r.unread)) { out.push(r); } });
    return byWaiting(out);
  }
  // pickerGroups groups the rooms as groupRooms in jump.go does.
  function pickerGroups(data, q, recent) {
    var fq = jumpFold(String(q).replace(/^\s*#?/, '').replace(/^\s+|\s+$/g, ''));
    var order = [], known = {}, active = [], retired = [], out = [];
    each(data.floors, function (f) {
      known[f.id] = true;
      if (f.id === data.shown) { order.unshift({ id: f.id, name: f.name }); } else { order.push({ id: f.id, name: f.name }); }
    });
    order.push({ id: '', name: 'Rooms' });
    each(data.rooms, function (r) {
      if (!known[r.floor]) { r.floor = ''; }
      (r.retired ? retired : active).push(r);
    });
    function on_(fid) { var rs = []; each(active, function (r) { if (r.floor === fid) { rs.push(r); } }); return rs; }
    if (!fq) {
      var w = waitingRooms(data);
      if (w.length) { out.push({ title: 'Waiting', waiting: true, rooms: w }); }
      each(order, function (f) {
        var rs = on_(f.id);
        if (rs.length) { out.push({ title: f.name, here: !!f.id && f.id === data.shown, rooms: byName(rs) }); }
      });
      if (retired.length) { out.push({ title: 'Retired', rooms: byName(retired) }); }
      return out;
    }
    each(order, function (f, i) {
      var rs = on_(f.id);
      if (!rs.length) { return; }
      var g = { title: f.name, here: !!f.id && f.id === data.shown, order: i };
      // A floor's name matches by prefix, word or substring, not fuzzily.
      var t = jumpTier(jumpFold(f.name), fq);
      if (f.id && t < 3) {
        g.match = true; g.best = t; g.rooms = byName(rs);
      } else {
        g.rooms = jumpRank(rs, q, recent);
        if (!g.rooms.length) { return; }
        g.best = g.rooms[0].tier;
      }
      out.push(g);
    });
    out.sort(function (a, b) { return a.best !== b.best ? a.best - b.best : a.order - b.order; });
    var rr = jumpRank(retired, q, recent);
    if (rr.length) { out.push({ title: 'Retired', rooms: rr }); }
    return out;
  }
  // markText puts text in el with the first match of q marked.
  function markText(el, s, q) {
    var i = q ? s.toLowerCase().indexOf(q.toLowerCase()) : -1;
    if (i < 0) { el.appendChild(d.createTextNode(s)); return; }
    var m = d.createElement('mark');
    m.textContent = s.slice(i, i + q.length);
    el.appendChild(d.createTextNode(s.slice(0, i)));
    el.appendChild(m);
    el.appendChild(d.createTextNode(s.slice(i + q.length)));
  }
  function countSpan(r) {
    var c = d.createElement('span');
    var sr = d.createElement('span');
    sr.className = 'sr-only';
    c.className = r.mentions ? 'count count-mention' : 'count';
    c.appendChild(d.createTextNode(r.mentions ? '@' + r.mentions : String(r.unread)));
    sr.textContent = r.mentions ? ' mentions' : ' unread';
    c.appendChild(sr);
    return c;
  }

  var jump = null; // the dialog's elements, built on first open
  var jumpReturning = false; // focus going back to where the picker opened from
  function isPhone() { return !!(window.matchMedia && window.matchMedia('(max-width: 800px)').matches); }
  function jumpBuild() {
    var back = d.createElement('div');
    back.className = 'jump-backdrop';
    back.hidden = true;
    var box = d.createElement('div');
    box.className = 'jump';
    box.setAttribute('role', 'dialog');
    box.setAttribute('aria-modal', 'true');
    box.setAttribute('aria-label', 'Find a room');
    var grab = d.createElement('div');
    grab.className = 'jump-grab only-phone';
    grab.setAttribute('aria-hidden', 'true');
    var input = d.createElement('input');
    input.className = 'jump-input';
    input.type = 'text';
    input.id = 'jump-input';
    input.setAttribute('role', 'combobox');
    input.setAttribute('aria-autocomplete', 'list');
    input.setAttribute('aria-expanded', 'true');
    input.setAttribute('aria-controls', 'jump-list');
    input.setAttribute('aria-label', 'Find a room');
    input.setAttribute('autocomplete', 'off');
    input.setAttribute('autocapitalize', 'off');
    input.setAttribute('spellcheck', 'false');
    input.setAttribute('enterkeyhint', 'go');
    input.placeholder = 'Find a room, or type a floor';
    var head = d.createElement('div');
    head.className = 'jump-head';
    var kbd = d.createElement('kbd');
    kbd.className = 'jump-key hide-phone';
    kbd.textContent = 'esc';
    kbd.setAttribute('aria-hidden', 'true');
    var close = d.createElement('button');
    close.type = 'button';
    close.className = 'btn btn-sm only-phone';
    close.textContent = 'Cancel';
    head.appendChild(input);
    head.appendChild(kbd);
    head.appendChild(close);
    var list = d.createElement('div');
    list.className = 'jump-list';
    list.id = 'jump-list';
    list.setAttribute('role', 'listbox');
    list.setAttribute('aria-label', 'Rooms');
    var foot = d.createElement('p');
    foot.className = 'jump-foot text-faint text-sm hide-phone';
    foot.textContent = '↑↓ move between rooms · Enter open · ' + (apple ? '⌘' : 'Ctrl+') + 'Enter new tab · Type a room or a floor · ' +
      (apple ? '⌥' : 'Alt+') + '↓ next room';
    box.appendChild(grab);
    box.appendChild(head);
    box.appendChild(list);
    box.appendChild(foot);
    back.appendChild(box);
    d.body.appendChild(back);
    jump = { back: back, box: box, input: input, list: list, rows: [], sel: 0, prev: null };
    on(input, 'input', function () { jumpRender(true); });
    on(input, 'keydown', jumpKey);
    on(close, 'click', jumpClose);
    on(back, 'mousedown', function (e) { if (e.target === back) { e.preventDefault(); jumpClose(); } });
    on(back, 'click', function (e) { if (e.target === back) { jumpClose(); } });
    on(list, 'mousemove', function (e) {
      var li = jumpRowOf(e.target);
      if (li && li.jumpIndex !== jump.sel) { jumpSelect(li.jumpIndex, false); }
    });
    on(list, 'mousedown', function (e) { e.preventDefault(); }); // keep focus where it is
    on(list, 'click', function (e) {
      var li = jumpRowOf(e.target);
      if (li) { jumpGo(li.jumpIndex, e.metaKey || e.ctrlKey); }
    });
    // Escape closes it when the field isn't focused (a phone, before the
    // field is tapped).
    on(d, 'keydown', function (e) {
      if (jumpIsOpen() && e.target !== input && (e.key === 'Escape' || e.key === 'Esc' || e.keyCode === 27)) { e.preventDefault(); jumpClose(); }
    });
  }
  function jumpRowOf(el) {
    while (el && el !== jump.list) { if (el.jumpIndex !== undefined) { return el; } el = el.parentNode; }
    return null;
  }
  // jumpRender lists the groups; typed (a change to the field) selects the
  // first room, else the first that isn't the room you're in.
  function jumpRender(typed) {
    var q = jump.input.value;
    var trimmed = q.replace(/^\s*#?/, '').replace(/^\s+|\s+$/g, '');
    var data = pickerData();
    var groups = pickerGroups(data, q, jumpRecent());
    var many = data.floors.length > 1;
    var rows = [];
    while (jump.list.firstChild) { jump.list.removeChild(jump.list.firstChild); }
    if (!groups.length) {
      var none = d.createElement('p');
      none.className = 'jump-empty text-muted';
      none.textContent = trimmed ? 'No room or floor matches.' : 'No rooms yet.';
      jump.list.appendChild(none);
    }
    each(groups, function (g, gi) {
      var grp = d.createElement('div');
      grp.className = 'jump-group';
      grp.setAttribute('role', 'group');
      grp.setAttribute('aria-labelledby', 'jump-sec-' + gi);
      var sec = d.createElement('div');
      sec.className = 'jump-section' + (g.match ? ' is-match' : '');
      sec.id = 'jump-sec-' + gi;
      var st = d.createElement('span');
      st.className = 'jump-section-name';
      markText(st, g.title, g.match ? trimmed : '');
      sec.appendChild(st);
      if (g.here) {
        var here = d.createElement('span');
        here.className = 'jump-here';
        here.textContent = "you're here";
        sec.appendChild(here);
      }
      if (g.match) {
        var n = d.createElement('span');
        n.className = 'jump-here jump-section-count';
        n.textContent = g.rooms.length + (g.rooms.length === 1 ? ' room' : ' rooms');
        sec.appendChild(n);
      }
      grp.appendChild(sec);
      each(g.rooms, function (r) {
        var i = rows.length;
        rows.push(r);
        var li = d.createElement('div');
        li.id = 'jump-opt-' + i;
        li.className = 'jump-row' + (r.retired ? ' is-retired' : '') + (r.current ? ' is-current' : '');
        li.setAttribute('role', 'option');
        li.jumpIndex = i;
        var name = d.createElement('span');
        name.className = 'jump-name';
        var hash = d.createElement('span');
        hash.className = 'jump-hash';
        hash.setAttribute('aria-hidden', 'true');
        hash.textContent = '#';
        name.appendChild(hash);
        markText(name, r.name, g.match ? '' : trimmed);
        li.appendChild(name);
        var meta = g.waiting && many ? data.names[r.floor] : r.team;
        if (meta) {
          var t = d.createElement('span');
          t.className = 'jump-team';
          if (g.waiting && many) {
            var srOn = d.createElement('span');
            srOn.className = 'sr-only';
            srOn.textContent = 'on ';
            t.appendChild(srOn);
          }
          t.appendChild(d.createTextNode(meta));
          li.appendChild(t);
        }
        if (r.retired) { var tag = d.createElement('span'); tag.className = 'tag'; tag.textContent = 'Retired'; li.appendChild(tag); }
        if (r.current) {
          var cur = d.createElement('span');
          cur.className = 'jump-team jump-open-now';
          cur.textContent = 'open now';
          li.appendChild(cur);
        } else if (r.mentions || r.unread) {
          li.appendChild(countSpan(r));
        }
        grp.appendChild(li);
      });
      jump.list.appendChild(grp);
    });
    if (trimmed) {
      // A search made from a room offers "Only #room" (here=), as the
      // sidebar's search form did.
      var hereRoom = attr($('#shell'), 'data-room');
      var sr = { search: true, href: '/search?q=' + enc(q.replace(/^\s+|\s+$/g, '')) + (hereRoom ? '&here=' + enc(hereRoom) : ''), q: trimmed };
      var srow = d.createElement('div');
      srow.id = 'jump-opt-' + rows.length;
      srow.className = 'jump-row jump-row-search';
      srow.setAttribute('role', 'option');
      srow.jumpIndex = rows.length;
      var sn = d.createElement('span');
      sn.className = 'jump-name';
      sn.textContent = 'Search messages for “' + trimmed + '”';
      srow.appendChild(sn);
      rows.push(sr);
      jump.list.appendChild(srow);
    }
    jump.rows = rows;
    var first = 0;
    if (!typed) {
      for (var i = 0; i < rows.length; i++) { if (!rows[i].current) { first = i; break; } }
    }
    jumpSelect(first, true);
    if (!typed) { jump.list.scrollTop = 0; }
  }
  function jumpSelect(i, scroll) {
    var n = jump.rows.length;
    if (!n) { jump.input.removeAttribute('aria-activedescendant'); return; }
    jump.sel = (i + n) % n;
    each($$('.jump-row', jump.list), function (li) {
      var on_ = li.jumpIndex === jump.sel;
      li.setAttribute('aria-selected', on_ ? 'true' : 'false');
      li.className = li.className.replace(/\s*is-selected/g, '') + (on_ ? ' is-selected' : '');
      if (on_ && scroll) {
        var lt = li.offsetTop, lb = lt + li.offsetHeight, st = jump.list.scrollTop;
        // Leave room for the sticky floor heading above the row.
        var sec = li.parentNode !== jump.list ? $('.jump-section', li.parentNode) : null;
        var pad = sec ? sec.offsetHeight : 0;
        if (lt - pad < st) { jump.list.scrollTop = Math.max(0, lt - pad); } else if (lb > st + jump.list.clientHeight) { jump.list.scrollTop = lb - jump.list.clientHeight; }
      }
    });
    jump.input.setAttribute('aria-activedescendant', 'jump-opt-' + jump.sel);
  }
  function jumpGo(i, newTab) {
    var r = jump.rows[i];
    if (!r) { return; }
    if (newTab) {
      window.open(r.href, '_blank');
      jumpClose();
      return;
    }
    window.location.href = r.href;
  }
  function jumpKey(e) {
    var k = e.key || '';
    var ctrlOnly = e.ctrlKey && !e.metaKey && !e.altKey;
    if (k === 'ArrowDown' || k === 'Down' || (ctrlOnly && (k === 'n' || k === 'N'))) {
      e.preventDefault(); jumpSelect(jump.sel + 1, true);
    } else if (k === 'ArrowUp' || k === 'Up' || (ctrlOnly && (k === 'p' || k === 'P'))) {
      e.preventDefault(); jumpSelect(jump.sel - 1, true);
    } else if (k === 'Enter' || e.keyCode === 13) {
      if (e.isComposing) { return; }
      e.preventDefault(); jumpGo(jump.sel, e.metaKey || e.ctrlKey);
    } else if (k === 'Escape' || k === 'Esc' || e.keyCode === 27) {
      e.preventDefault(); e.stopPropagation(); jumpClose();
    } else if (k === 'Tab') {
      e.preventDefault(); // the field is the dialog's only stop
    }
  }
  function jumpIsOpen() { return !!(jump && !jump.back.hidden); }
  // jumpOpen opens the picker. It focuses its field on a desktop, or when
  // asked (the search box, "/", ⌘K); on a phone otherwise it doesn't, so
  // the keyboard stays down until the field is tapped (0122).
  function jumpOpen(opts) {
    opts = opts || {};
    if (!jump) { jumpBuild(); }
    var focus = opts.focus || !isPhone();
    if (jumpIsOpen()) {
      if (focus) { jump.input.focus(); jump.input.select(); }
      return;
    }
    jump.prev = d.activeElement;
    closeSidebar();
    jump.input.value = '';
    jump.back.hidden = false;
    d.documentElement.className += ' jump-open';
    jumpRender(false);
    if (focus) { jump.input.focus(); } else if (d.activeElement && d.activeElement.blur) { d.activeElement.blur(); }
  }
  function jumpClose() {
    if (!jumpIsOpen()) { return; }
    jump.back.hidden = true;
    jump.input.blur();
    d.documentElement.className = d.documentElement.className.replace(/\s*jump-open/g, '');
    var p = jump.prev;
    jump.prev = null;
    if (p && p.focus && p !== d.body) {
      jumpReturning = true;
      try { p.focus(); } catch (e) {}
      jumpReturning = false;
    }
  }
  // Capture phase, so it works while the composer (or anything else) has
  // focus and overrides the browser's own Ctrl+K. Cmd/Ctrl+Shift+K is left
  // to the browser (0122: there is no floors mode).
  d.addEventListener('keydown', function (e) {
    var k = e.key || '';
    if ((k !== 'k' && k !== 'K' && e.keyCode !== 75) || e.altKey || e.shiftKey) { return; }
    if (apple ? !(e.metaKey && !e.ctrlKey) : !(e.ctrlKey && !e.metaKey)) { return; }
    if (!$('#room-list-wrap')) { return; } // not a signed-in page
    e.preventDefault();
    e.stopPropagation();
    jumpOpen({ focus: true });
  }, true);
  // The openers are links to /jump without script: the sidebar's search
  // icon, the floor's name above the room list (swapped with the list on a
  // live refresh, so clicks are delegated) and the room's title.
  on(d, 'click', function (e) {
    var btn = closest(e.target, '[data-jump-open]');
    if (!btn || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button) { return; }
    if (!$('#room-list-wrap')) { return; }
    e.preventDefault();
    // On a phone, the floor's name and the room's title open it to
    // browse, without the keyboard; the search icon to type.
    jumpOpen({ focus: /\bjump-btn\b/.test(btn.className) });
  });
  // The sidebar's search box opens the picker, which takes the typing; its
  // last row searches messages. Without script it is a plain search form.
  each($$('[data-side-search]'), function (box) {
    on(box, 'focus', function () {
      if (jumpReturning) { return; }
      jumpOpen({ focus: true });
    });
  });

  // ── stepping through rooms (0122) ──────────────────────────────────────
  // Alt+↓ / Alt+↑: the next or previous room on the shown floor (the
  // sidebar's list, wrapping round); Alt+Shift+↓: the room waiting most
  // (mentions, then unread) on any floor. Not in a field with text in it,
  // where Alt (Option)+↑/↓ moves the caret by paragraph.
  function nextRoomHref(step) {
    var links = $$('#floor-rooms a.room-link');
    if (!links.length) { return null; }
    var at = -1;
    each(links, function (a, i) { if (attr(a, 'aria-current') === 'page') { at = i; } });
    var i = at < 0 ? (step > 0 ? 0 : links.length - 1) : (at + step + links.length) % links.length;
    return i === at ? null : attr(links[i], 'href');
  }
  function nextWaitingHref() {
    var w = waitingRooms(pickerData());
    return w.length ? w[0].href : null;
  }
  on(d, 'keydown', function (e) {
    var k = e.key || '';
    if (!e.altKey || e.ctrlKey || e.metaKey) { return; }
    var down = k === 'ArrowDown' || k === 'Down', up = k === 'ArrowUp' || k === 'Up';
    if ((!down && !up) || jumpIsOpen() || !$('#room-list-wrap')) { return; }
    var t = e.target;
    if (t && t.tagName === 'SELECT') { return; }
    if (t && (/^(INPUT|TEXTAREA)$/.test(t.tagName) && t.value || t.isContentEditable && t.textContent)) { return; }
    if (e.shiftKey && !down) { return; }
    var href = e.shiftKey ? nextWaitingHref() : nextRoomHref(down ? 1 : -1);
    if (!href) { return; }
    e.preventDefault();
    window.location.href = href;
  });

  // ── the phone's menu dot (0122) ────────────────────────────────────────
  // A dot on ☰ when a room other than this one has something waiting:
  // accent for a mention. The server renders it; the stream's counts and
  // live refreshes keep it current.
  function menuDot() {
    var any = false, mention = false;
    each(pickerData().rooms, function (r) {
      if (r.current || r.retired) { return; }
      if (r.mentions) { mention = true; }
      if (r.mentions || r.unread) { any = true; }
    });
    each($$('[data-menu-dot]'), function (dot) {
      dot.hidden = !any;
      dot.className = 'menu-dot' + (mention ? ' is-mention' : '');
      var btn = dot.parentNode;
      if (btn) { btn.setAttribute('aria-label', 'Rooms' + (mention ? ', a mention waiting' : any ? ', unread messages waiting' : '')); }
    });
  }
  if ($('[data-menu-dot]') && $('#room-list-wrap')) { menuDot(); }

  // Rooms added or removed over the stream swap the sidebar's list; an
  // open picker follows it.
  function jumpRefresh() {
    if (jumpIsOpen()) { jumpRender(true); }
    menuDot();
    accountApply();
  }

  // ── pinned account section (0100) ──────────────────────────────────────
  // The compact layout (is-compact: sticky, the hairline and the upward
  // shadow, the essentials only and the "N more" toggle in the label row)
  // applies only when the rooms plus the full list would not fit. It is
  // measured here with the full list showing, per viewport, and again
  // whenever the scroller's size or the room list changes: a short sidebar
  // looks exactly as before, and without script it always does. Collapsed
  // or open is remembered per device in the agora_account cookie; the
  // server renders the full list and marks what collapsing hides
  // (data-account-more).
  var ACCOUNT_COOKIE = 'agora_account';
  function accountIsOpen() { return (' ' + d.cookie).indexOf(' ' + ACCOUNT_COOKIE + '=open') >= 0; }
  function accountApply() {
    var sec = $('[data-side-account]');
    var scroll = $('.sidebar-scroll');
    if (!sec || !scroll) { return; }
    var more = $$('[data-account-more]', sec);
    var toggle = $('[data-account-toggle]', sec);
    // Measure with the full list and without the compact styling.
    sec.className = sec.className.replace(/\s*\bis-compact\b/g, '');
    each(more, function (li) { li.hidden = false; });
    if (toggle) { toggle.hidden = true; }
    var compact = more.length > 0 && scroll.clientHeight > 0 && scroll.scrollHeight > scroll.clientHeight + 1;
    if (!compact) { return; }
    sec.className += ' is-compact';
    var open = accountIsOpen();
    each(more, function (li) { li.hidden = !open; });
    if (!toggle) { return; }
    toggle.hidden = false;
    var to = open ? 'collapsed' : 'open';
    toggle.href = '/settings/sidebar?account=' + to + '&next=' + enc(location.pathname + location.search);
    toggle.setAttribute('data-account-toggle', to);
    toggle.setAttribute('aria-expanded', open ? 'true' : 'false');
    toggle.textContent = open ? 'Less' : (attr(toggle, 'data-more') || 'More');
  }
  accountApply();
  each($$('[data-account-toggle]'), function (a) {
    on(a, 'click', function (e) {
      if (e.metaKey || e.ctrlKey || e.shiftKey || e.button) { return; }
      e.preventDefault();
      var open = attr(a, 'data-account-toggle') === 'open';
      d.cookie = ACCOUNT_COOKIE + '=' + (open ? 'open' : 'collapsed') + '; path=/; max-age=31536000; samesite=lax';
      accountApply();
      a.focus();
    });
  });
  // Re-measure when the scroller changes size (a resized window, the phone
  // sheet opening), at most once a frame.
  (function () {
    var scroll = $('.sidebar-scroll');
    var queued = false;
    var later = function () {
      if (queued) { return; }
      queued = true;
      requestAnimationFrame(function () { queued = false; accountApply(); });
    };
    if (scroll && typeof window.ResizeObserver === 'function') {
      new window.ResizeObserver(later).observe(scroll);
    } else {
      on(window, 'resize', later);
    }
  })();

  // ── floors animations (0099) ──────────────────────────────────────────
  // A removed floor crumbles, a deleted room drops to the Basement and a
  // restored room rises back, each under 600 ms (the CSS keyframes run
  // 450 ms). Under prefers-reduced-motion the same classes run a plain
  // fade instead (CSS decides; script only adds the class and waits).
  var ANIM_MS = 500; // the longest keyframes, plus a little
  function animateThen(els, cls, fn) {
    var done = false;
    var finish = function () { if (done) { return; } done = true; fn(); };
    each(els, function (el) { if (el) { el.className += ' ' + cls; } });
    if (!els.length || !els[0]) { finish(); return; }
    on(els[0], 'animationend', finish);
    setTimeout(finish, ANIM_MS);
  }
  // Removing a floor crumbles its card before the form submits.
  each($$('.floor-card[data-floor-id]'), function (card) {
    each($$('form[action^="/floors/"][action$="/remove"]', card), function (f) {
      on(f, 'submit', function (e) {
        if (attr(f, 'data-animating')) { return; }
        e.preventDefault();
        f.setAttribute('data-animating', '1');
        animateThen([card], 'is-crumbling', function () { f.submit(); });
      });
    });
  });
  // Deleting a room (the settings' danger zone) drops it, its sidebar row
  // and the danger card, to the Basement before the form submits.
  each($$('[data-room-delete-form]'), function (f) {
    on(f, 'submit', function (e) {
      if (attr(f, 'data-animating')) { return; }
      e.preventDefault();
      f.setAttribute('data-animating', '1');
      var row = $('#room-list-wrap a.room-link[aria-current="page"]');
      animateThen([closest(f, '.card') || f, row], 'is-dropping', function () { f.submit(); });
    });
  });
  // A restored room rises back onto its floor: Restore comes back to
  // /floors?restored=<slug>, and every row naming it rises.
  (function () {
    var m = /(?:[?&])restored=([^&]+)/.exec(location.search);
    if (!m) { return; }
    var slug = decodeURIComponent(m[1]);
    var rows = [];
    each($$('[data-slug]'), function (a) { if (attr(a, 'data-slug') === slug) { rows.push(a); } });
    animateThen(rows, 'is-raising', function () {
      each(rows, function (a) { a.className = a.className.replace(/\s*\bis-raising\b/g, ''); });
    });
  })();

  // ── search autocomplete (0070) ─────────────────────────────────────────
  // The sidebar's search box and the search page's field suggest what the
  // word at the cursor could be, like Slack: in: or # a room (the
  // switcher's rooms and ranking above, from the sidebar on the page),
  // from: or @ a person or agent and team: a team (one small request,
  // /search/suggest, the first time the field gets focus), has:, is: and
  // order: their values, after: and before: a date, and the start of a
  // word the operators it could begin. Up and Down choose, Tab or Return
  // takes the suggestion, Esc closes the list and then clears the field.
  // A field holding just "#room" opens the room on Return.
  var SEARCH_OPS = [
    ['in', 'Only in a room'],
    ['from', 'Only from a person or agent'],
    ['team', 'Only in a team’s rooms'],
    ['has', 'Only messages with files'],
    ['is', 'Only messages, replies, tasks, pins or files'],
    ['after', 'On or after a date'],
    ['before', 'Before a date'],
    ['order', 'Newest first or best match']
  ];
  var SEARCH_VALUES = {
    has: [['file', 'Has a file attached']],
    is: [['message', 'Messages'], ['reply', 'Thread replies'], ['task', 'Tasks'], ['pin', 'Pinned notes'], ['file', 'Files']],
    order: [['newest', 'Newest first'], ['relevance', 'Best match first']]
  };
  var suggestData = null, suggestLoading = false, suggestWaiting = [];
  function suggestLoad(cb) {
    if (suggestData) { if (cb) { cb(); } return; }
    if (cb) { suggestWaiting.push(cb); }
    if (suggestLoading) { return; }
    suggestLoading = true;
    getHTML('/search/suggest', function (t) {
      var data = null;
      try { data = t ? JSON.parse(t) : null; } catch (e) { data = null; }
      suggestData = data && data.people ? data : { people: [], teams: [] };
      suggestLoading = false;
      var w = suggestWaiting;
      suggestWaiting = [];
      each(w, function (f) { f(); });
    });
  }
  // suggestRank orders items by the switcher's match tiers (jumpTier) on
  // the given fields, then by the first field.
  function suggestRank(items, q, fields) {
    q = jumpFold(q);
    var out = [];
    each(items || [], function (it) {
      var t = 4;
      for (var i = 0; i < fields.length; i++) { t = Math.min(t, jumpTier(jumpFold(it[fields[i]]), q)); }
      if (t < 4) { out.push({ it: it, tier: t, key: jumpFold(it[fields[0]]) }); }
    });
    out.sort(function (a, b) {
      if (a.tier !== b.tier) { return a.tier - b.tier; }
      return a.key < b.key ? -1 : a.key > b.key ? 1 : 0;
    });
    var res = [];
    each(out, function (o) { res.push(o.it); });
    return res;
  }
  function suggestQuote(s) { return /[\s"]/.test(s) ? '"' + s.replace(/"/g, '') + '"' : s; }
  function suggestToday() {
    var t = new Date();
    function p(n) { return n < 10 ? '0' + n : String(n); }
    return t.getFullYear() + '-' + p(t.getMonth() + 1) + '-' + p(t.getDate());
  }

  var suggestN = 0;
  function suggestAttach(input) {
    var anchor = input.parentNode;
    var id = 'suggest-' + (++suggestN);
    var list = d.createElement('div');
    list.className = 'suggest';
    list.id = id;
    list.hidden = true;
    list.setAttribute('role', 'listbox');
    list.setAttribute('aria-label', 'Search suggestions');
    anchor.className += ' suggest-anchor';
    anchor.appendChild(list);
    input.setAttribute('role', 'combobox');
    input.setAttribute('aria-autocomplete', 'list');
    input.setAttribute('aria-expanded', 'false');
    input.setAttribute('aria-controls', id);
    var st = { rows: [], sel: -1, start: 0, end: 0, closed: false };

    // The word at the cursor: [start, end) in the field.
    function token() {
      var v = input.value;
      var caret = typeof input.selectionStart === 'number' ? input.selectionStart : v.length;
      var s = caret, e = caret;
      while (s > 0 && !/\s/.test(v.charAt(s - 1))) { s--; }
      while (e < v.length && !/\s/.test(v.charAt(e))) { e++; }
      return { start: s, end: e, text: v.slice(s, caret) };
    }
    function roomRows(q) {
      var rows = [];
      each(jumpRank(jumpRooms(), q, jumpRecent()).slice(0, 8), function (r) {
        rows.push({ group: 'Rooms', main: '#' + r.slug, desc: r.name !== r.slug ? r.name : (r.team || ''),
          retired: r.retired, insert: 'in:' + suggestQuote(r.slug) + ' ', href: r.href });
      });
      return rows;
    }
    function personRows(q) {
      var rows = [];
      each(suggestRank(suggestData.people, q, ['handle', 'name']).slice(0, 8), function (p) {
        rows.push({ group: 'People and agents', main: '@' + p.handle, desc: p.name + (p.agent ? ' · agent' : ''),
          insert: 'from:' + suggestQuote(p.handle) + ' ' });
      });
      return rows;
    }
    function teamRows(q) {
      var rows = [];
      each(suggestRank(suggestData.teams, q, ['slug', 'name']).slice(0, 8), function (t) {
        rows.push({ group: 'Teams', main: t.slug, desc: t.name, insert: 'team:' + suggestQuote(t.slug) + ' ' });
      });
      return rows;
    }
    // rowsFor is the suggestions for the word w, and whether the first is
    // chosen already (not for operator names: Return still searches).
    function rowsFor(w) {
      var m = /^([a-zA-Z]+):(.*)$/.exec(w);
      var c = w.charAt(0), rows = [], pre = true;
      if (c === '#') {
        rows = roomRows(w.slice(1));
      } else if (c === '@') {
        if (!suggestData) { suggestLoad(render); return { rows: [], pre: true }; }
        rows = personRows(w.slice(1));
      } else if (m) {
        var op = m[1].toLowerCase(), val = m[2].replace(/^"/, '');
        if (op === 'in') {
          rows = roomRows(val.replace(/^#/, ''));
        } else if (op === 'from' || op === 'team') {
          if (!suggestData) { suggestLoad(render); return { rows: [], pre: true }; }
          rows = op === 'from' ? personRows(val.replace(/^@/, '')) : teamRows(val);
        } else if (SEARCH_VALUES[op]) {
          each(SEARCH_VALUES[op], function (pair) {
            if (jumpFold(pair[0]).indexOf(jumpFold(val)) === 0) {
              rows.push({ group: op + ':', main: pair[0], desc: pair[1], insert: op + ':' + pair[0] + ' ' });
            }
          });
        } else if (op === 'after' || op === 'before' || op === 'on') {
          if (!/^\d{4}-\d{2}-\d{2}$/.test(val)) {
            rows.push({ group: op + ':', main: 'YYYY-MM-DD', desc: 'a date; today is ' + suggestToday(), insert: op + ':' + suggestToday() + ' ' });
          }
        }
      } else if (/^[a-zA-Z]+$/.test(w)) {
        each(SEARCH_OPS, function (o) {
          if (o[0].indexOf(w.toLowerCase()) === 0 && o[0] !== w.toLowerCase()) {
            rows.push({ group: 'Search options', main: o[0] + ':', desc: o[1], insert: o[0] + ':', again: true });
          }
        });
        pre = false;
      }
      return { rows: rows, pre: pre };
    }
    function close() {
      list.hidden = true;
      input.setAttribute('aria-expanded', 'false');
      input.removeAttribute('aria-activedescendant');
      st.rows = [];
      st.sel = -1;
    }
    function isOpen() { return !list.hidden; }
    function render() {
      if (st.closed || d.activeElement !== input) { close(); return; }
      var t = token();
      st.start = t.start;
      st.end = t.end;
      var r = t.text ? rowsFor(t.text) : { rows: [], pre: false };
      st.rows = r.rows;
      while (list.firstChild) { list.removeChild(list.firstChild); }
      if (!r.rows.length) { close(); return; }
      var group = null, box = null, gi = 0;
      each(r.rows, function (row, i) {
        if (row.group !== group) {
          group = row.group;
          box = d.createElement('div');
          box.setAttribute('role', 'group');
          var head = d.createElement('div');
          head.className = 'suggest-head';
          head.id = id + '-g' + (gi++);
          head.setAttribute('role', 'presentation');
          head.textContent = group;
          box.setAttribute('aria-labelledby', head.id);
          box.appendChild(head);
          list.appendChild(box);
        }
        var o = d.createElement('div');
        o.id = id + '-opt-' + i;
        o.className = 'suggest-row' + (row.retired ? ' is-retired' : '');
        o.setAttribute('role', 'option');
        o.suggestIndex = i;
        var main = d.createElement('span');
        main.className = 'suggest-main';
        main.textContent = row.main;
        o.appendChild(main);
        if (row.desc) {
          var desc = d.createElement('span');
          desc.className = 'suggest-desc';
          desc.textContent = row.desc;
          o.appendChild(desc);
        }
        if (row.retired) { var tag = d.createElement('span'); tag.className = 'tag'; tag.textContent = 'Retired'; o.appendChild(tag); }
        box.appendChild(o);
      });
      var foot = d.createElement('p');
      foot.className = 'suggest-foot hide-phone';
      foot.setAttribute('aria-hidden', 'true');
      foot.textContent = '↑↓ to choose, Tab or Return to take' +
        (r.rows[0].href && /^\s*#\S*\s*$/.test(input.value) ? ', Return opens the room' : '') + ', Esc to close';
      list.appendChild(foot);
      list.hidden = false;
      input.setAttribute('aria-expanded', 'true');
      select(r.pre ? 0 : -1);
    }
    function select(i) {
      var n = st.rows.length;
      if (i === -2) { i = n - 1; } // up from the top wraps to the last
      st.sel = (!n || i < 0) ? -1 : i % n; // -1: nothing chosen
      each($$('.suggest-row', list), function (o) {
        var on_ = o.suggestIndex === st.sel;
        o.setAttribute('aria-selected', on_ ? 'true' : 'false');
        o.className = o.className.replace(/\s*is-selected/g, '') + (on_ ? ' is-selected' : '');
        if (on_) {
          var lt = o.offsetTop, lb = lt + o.offsetHeight;
          if (lt < list.scrollTop) { list.scrollTop = lt; } else if (lb > list.scrollTop + list.clientHeight) { list.scrollTop = lb - list.clientHeight; }
        }
      });
      if (st.sel >= 0) { input.setAttribute('aria-activedescendant', id + '-opt-' + st.sel); } else { input.removeAttribute('aria-activedescendant'); }
    }
    function accept(i) {
      var row = st.rows[i];
      if (!row) { return; }
      var v = input.value;
      var before = v.slice(0, st.start), rest = v.slice(st.end);
      if (/\s$/.test(row.insert)) { rest = rest.replace(/^\s+/, ''); }
      input.value = before + row.insert + rest;
      var caret = before.length + row.insert.length;
      try { input.setSelectionRange(caret, caret); } catch (e) {}
      if (row.again) { render(); } else { close(); }
    }
    function go(i, newTab) {
      var row = st.rows[i];
      close();
      if (newTab) { window.open(row.href, '_blank'); return; }
      window.location.href = row.href;
    }
    on(input, 'focus', function () { suggestLoad(null); });
    on(input, 'input', function () { st.closed = false; render(); });
    on(input, 'blur', close);
    on(input, 'click', function () { if (!st.closed) { render(); } });
    on(input, 'keydown', function (e) {
      var k = e.key || '';
      if (e.isComposing) { return; }
      if (k === 'ArrowDown' || k === 'Down') {
        e.preventDefault();
        if (!isOpen()) { st.closed = false; render(); if (isOpen() && st.sel < 0) { select(0); } return; }
        select(st.sel + 1);
      } else if (k === 'ArrowUp' || k === 'Up') {
        if (!isOpen()) { return; }
        e.preventDefault();
        select(st.sel <= 0 ? -2 : st.sel - 1); // -2 wraps to the last
      } else if (k === 'Enter' || e.keyCode === 13) {
        if (!isOpen() || st.sel < 0) { return; }
        e.preventDefault();
        var row = st.rows[st.sel];
        if (row.href && /^\s*#\S*\s*$/.test(input.value)) { go(st.sel, e.metaKey || e.ctrlKey); return; }
        accept(st.sel);
      } else if (k === 'Tab' && !e.shiftKey && !e.altKey && !e.metaKey && !e.ctrlKey) {
        if (!isOpen() || !st.rows.length) { return; }
        e.preventDefault();
        accept(st.sel >= 0 ? st.sel : 0);
      } else if (k === 'Escape' || k === 'Esc' || e.keyCode === 27) {
        // Close the list first, then clear the field.
        if (isOpen()) {
          e.preventDefault(); e.stopPropagation();
          st.closed = true;
          close();
        } else if (input.value) {
          e.preventDefault(); e.stopPropagation();
          input.value = '';
        }
      }
    });
    on(list, 'mousedown', function (e) { e.preventDefault(); }); // keep focus in the field
    on(list, 'mousemove', function (e) {
      var o = closest(e.target, '.suggest-row');
      if (o && o.suggestIndex !== st.sel) { select(o.suggestIndex); }
    });
    on(list, 'click', function (e) {
      var o = closest(e.target, '.suggest-row');
      if (o) { accept(o.suggestIndex); }
    });
  }
  each($$('[data-search-input], [data-search-page-input]'), suggestAttach);

  // ── copy buttons ───────────────────────────────────────────────────────
  each($$('[data-copy]'), function (btn) {
    on(btn, 'click', function () {
      var el = $(attr(btn, 'data-copy'));
      if (!el) { return; }
      var value = el.textContent;
      var label = $('[data-copy-label]', btn);
      var done = function () { text(label, 'Copied'); };
      var range = d.createRange();
      range.selectNodeContents(el);
      var sel = window.getSelection();
      sel.removeAllRanges();
      sel.addRange(range);
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(value).then(done, function () {
          try { if (d.execCommand('copy')) { done(); } } catch (e) {}
        });
      } else {
        try { if (d.execCommand('copy')) { done(); } } catch (e) {}
      }
    });
  });

  // ── copy link to a message or thread (0074) ────────────────────────────
  // The buttons are links (/m/{id}, /t/{id}) that work without script; a
  // click copies the full URL instead and says so for a moment. Delegated:
  // messages arrive live.
  function copyText(value, done) {
    var fallback = function () {
      var ta = d.createElement('textarea');
      ta.value = value;
      ta.setAttribute('readonly', '');
      ta.style.position = 'fixed';
      ta.style.top = '-1000px';
      d.body.appendChild(ta);
      ta.select();
      var ok = false;
      try { ok = d.execCommand('copy'); } catch (e) {}
      d.body.removeChild(ta);
      done(ok);
    };
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(value).then(function () { done(true); }, fallback);
    } else {
      fallback();
    }
  }
  on(d, 'click', function (e) {
    var a = closest(e.target, '[data-copy-link]');
    if (!a || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) { return; }
    e.preventDefault();
    var href = a.href || (location.protocol + '//' + location.host + attr(a, 'href'));
    var title = attr(a, 'title');
    copyText(href, function (ok) {
      a.setAttribute('data-copied', ok ? 'Copied' : 'Could not copy');
      a.setAttribute('title', ok ? 'Link copied' : 'Could not copy the link');
      a.classList.add('is-copied');
      var said = a.parentNode && $('[data-copy-status]', a.parentNode);
      if (said) { said.textContent = ok ? 'Link copied' : 'Could not copy the link'; }
      window.setTimeout(function () {
        a.classList.remove('is-copied');
        a.setAttribute('title', title);
        if (said) { said.textContent = ''; }
      }, 1600);
    });
  });

  // ── key form: presets lock the scope boxes ─────────────────────────────
  each($$('[data-key-form]'), function (form) {
    var radios = $$('input[name="preset"]', form);
    var boxes = $$('input[name="scopes"]', form);
    function apply() {
      var checked = $('input[name="preset"]:checked', form);
      if (!checked) { return; }
      var preset = checked.value;
      var scopes = attr(checked, 'data-scopes').split(' ');
      each(boxes, function (box) {
        var locked = preset !== 'custom';
        if (locked) { box.checked = scopes.indexOf(box.value) !== -1; }
        box.disabled = locked;
        var label = closest(box, '.check');
        if (label) { label.className = locked ? 'check is-locked' : 'check'; }
      });
    }
    each(radios, function (r) { on(r, 'change', apply); });
    // Picking a room means "only these rooms".
    var list = $('input[name="room_mode"][value="list"]', form);
    each($$('input[name="rooms"]', form), function (box) {
      on(box, 'change', function () { if (box.checked && list) { list.checked = true; } });
    });
  });

  // ── delete room: the button waits for the typed name ───────────────────
  each($$('[data-confirm-form]'), function (form) {
    var input = $('[data-confirm-value]', form);
    var button = $('[data-confirm-submit]', form);
    if (!input || !button) { return; }
    function sync() { button.disabled = input.value.replace(/^\s+|\s+$/g, '') !== attr(input, 'data-confirm-value'); }
    on(input, 'input', sync);
    sync();
  });

  // ── agent form: runtime picks the model list and efforts ───────────────
  each($$('[data-agent-form]'), function (form) {
    var runtime = $('[data-runtime]', form);
    var model = $('[data-model]', form);
    var effort = $('[data-effort]', form);
    // The model <select> stays the source of truth. Each runtime's full
    // list is in a hidden [data-models-for] select; the visible one is
    // rebuilt from it (never by hiding options, which iOS Safari ignores).
    var customOpt = model ? $('option[data-custom]', model) : null;
    var filterBox = null, filterInput = null, filterCount = null;
    var filterMin = 15;

    function currentRuntime() {
      return runtime ? runtime.value : '';
    }

    function addOption(parent, value, label, selected, title) {
      var o = d.createElement('option');
      o.value = value;
      o.textContent = label;
      if (title) { o.title = title; }
      if (selected) { o.selected = true; }
      parent.appendChild(o);
      return o;
    }

    // rebuildModels fills the model select with the runtime's models that
    // match q, keeping Default, a custom model and the current choice. A
    // model matches when each word of q is in its ID, its label (name,
    // context, price) or its group ("OpenRouter · anthropic").
    function rebuildModels(q) {
      if (!model) { return; }
      var want = model.value;
      var src = $('[data-models-for="' + currentRuntime() + '"]', form);
      var first = model.options[0];
      while (first && first.nextSibling) { model.removeChild(first.nextSibling); }
      if (customOpt) { model.appendChild(customOpt); }
      q = (q || '').toLowerCase();
      var words = q.split(/\s+/).filter(function (w) { return w !== ''; });
      var total = 0, shown = 0, haveWant = want === '' || (customOpt && customOpt.value === want);
      if (src) {
        each(src.children, function (c) {
          var isGroup = c.tagName === 'OPTGROUP';
          var opts = isGroup ? c.children : [c];
          var target = model, group = null;
          each(opts, function (o) {
            total++;
            var v = o.value;
            var hay = (v + ' ' + o.textContent + ' ' + (isGroup ? c.label : '')).toLowerCase();
            var match = words.every(function (w) { return hay.indexOf(w) !== -1; });
            if (!match && v !== want) { return; }
            if (isGroup && !group) {
              group = d.createElement('optgroup');
              group.label = c.label;
              model.appendChild(group);
            }
            target = group || model;
            addOption(target, v, o.textContent, v === want, o.title);
            if (v === want) { haveWant = true; }
            if (match) { shown++; }
          });
        });
      }
      if (!haveWant) {
        // The choice is not in this runtime's list: fall back to Default.
        want = '';
      }
      model.selectedIndex = 0;
      each(model.options, function (o, i) { if (o.value === want) { model.selectedIndex = i; } });
      updateFilter(total, shown, q);
    }

    function updateFilter(total, shown, q) {
      if (!model) { return; }
      if (!filterBox && total > filterMin) {
        filterBox = d.createElement('div');
        filterBox.className = 'model-filter';
        filterInput = d.createElement('input');
        filterInput.type = 'search';
        filterInput.className = 'input input-mono';
        filterInput.id = model.id + '-filter';
        filterInput.placeholder = 'Filter models';
        filterInput.setAttribute('aria-label', 'Filter models');
        filterInput.setAttribute('aria-controls', model.id);
        filterInput.setAttribute('autocomplete', 'off');
        filterInput.setAttribute('autocapitalize', 'none');
        filterInput.setAttribute('autocorrect', 'off');
        filterInput.setAttribute('spellcheck', 'false');
        filterCount = d.createElement('span');
        filterCount.className = 'model-filter-count';
        filterCount.setAttribute('aria-live', 'polite');
        filterBox.appendChild(filterInput);
        filterBox.appendChild(filterCount);
        model.parentNode.insertBefore(filterBox, model);
        on(filterInput, 'input', function () { rebuildModels(filterInput.value); });
        // Enter in the filter must not submit the form.
        on(filterInput, 'keydown', function (e) {
          if (e.key === 'Enter' || e.keyCode === 13) { e.preventDefault(); model.focus(); }
        });
      }
      if (!filterBox) { return; }
      filterBox.hidden = total <= filterMin;
      text(filterCount, q ? shown + ' of ' + total + ' models' : total + ' models');
    }

    function syncRuntime() {
      if (!runtime) { return; }
      var opt = runtime.options[runtime.selectedIndex];
      if (!opt) { return; }
      if (model) {
        var defModel = attr(opt, 'data-default-model');
        var first = model.options[0];
        if (first) { text(first, defModel ? 'Default (' + defModel + ')' : 'Default'); }
        // A custom model belongs to the runtime it was saved with.
        if (customOpt && customOpt.parentNode) { customOpt.parentNode.removeChild(customOpt); }
        customOpt = null;
        if (filterInput) { filterInput.value = ''; }
        rebuildModels('');
      }
      text($('span[data-model-hint]', form), attr(opt, 'data-model-hint'));
      if (!effort) { return; }
      var defEffort = attr(opt, 'data-default-effort');
      text(effort.options[0], defEffort ? 'Default (' + defEffort + ')' : 'Default');
      var want = effort.value;
      var efforts = attr(opt, 'data-efforts').split(' ');
      while (effort.options.length > 1) { effort.options[1].parentNode.removeChild(effort.options[1]); }
      var found = false;
      each(efforts, function (e) {
        if (!e) { return; }
        var o = d.createElement('option');
        o.value = e;
        o.textContent = e;
        if (e === want) { o.selected = true; found = true; }
        effort.appendChild(o);
      });
      if (!found) { effort.selectedIndex = 0; }
    }
    on(runtime, 'change', syncRuntime);
    // Offer the filter for a long list from the start.
    if (model) { rebuildModels(''); }
    var warn = $('[data-access-warning]', form);
    function syncAccess() {
      var c = $('input[name="access"]:checked', form);
      if (warn) { warn.hidden = !c || c.value !== 'full'; }
    }
    each($$('[data-access]', form), function (r) { on(r, 'change', syncAccess); });
  });

  // ── agent form: the image model picker (0096) ──────────────────────────
  // OpenRouter's image models, grouped by author, filterable like the
  // model picker: the visible select is rebuilt from the hidden
  // [data-image-models] copy, keeping None, a custom value and the choice.
  each($$('select[data-image-model]'), function (sel) {
    var src = $('[data-image-models]', sel.parentNode);
    if (!src) { return; }
    var customOpt = $('option[data-custom]', sel);
    var box = null, input = null, count = null, min = 15;

    function ensureBox(total) {
      if (box || total <= min) { return; }
      box = d.createElement('div');
      box.className = 'model-filter';
      input = d.createElement('input');
      input.type = 'search';
      input.className = 'input input-mono';
      input.id = sel.id + '-filter';
      input.placeholder = 'Filter image models';
      input.setAttribute('aria-label', 'Filter image models');
      input.setAttribute('aria-controls', sel.id);
      input.setAttribute('autocomplete', 'off');
      input.setAttribute('autocapitalize', 'none');
      input.setAttribute('autocorrect', 'off');
      input.setAttribute('spellcheck', 'false');
      count = d.createElement('span');
      count.className = 'model-filter-count';
      count.setAttribute('aria-live', 'polite');
      box.appendChild(input);
      box.appendChild(count);
      sel.parentNode.insertBefore(box, sel);
      on(input, 'input', function () { rebuild(input.value); });
      on(input, 'keydown', function (e) {
        if (e.key === 'Enter' || e.keyCode === 13) { e.preventDefault(); sel.focus(); }
      });
    }

    function rebuild(q) {
      var want = sel.value;
      var first = sel.options[0];
      while (first && first.nextSibling) { sel.removeChild(first.nextSibling); }
      if (customOpt) { sel.appendChild(customOpt); }
      q = (q || '').toLowerCase();
      var words = q.split(/\s+/).filter(function (w) { return w !== ''; });
      var total = 0, shown = 0;
      each(src.children, function (c) {
        var isGroup = c.tagName === 'OPTGROUP';
        var group = null;
        each(isGroup ? c.children : [c], function (o) {
          total++;
          var hay = (o.value + ' ' + o.textContent + ' ' + (isGroup ? c.label : '')).toLowerCase();
          var match = words.every(function (w) { return hay.indexOf(w) !== -1; });
          if (!match && o.value !== want) { return; }
          if (isGroup && !group) {
            group = d.createElement('optgroup');
            group.label = c.label;
            sel.appendChild(group);
          }
          var n = d.createElement('option');
          n.value = o.value;
          n.textContent = o.textContent;
          if (o.title) { n.title = o.title; }
          (group || sel).appendChild(n);
          if (match) { shown++; }
        });
      });
      sel.selectedIndex = 0;
      each(sel.options, function (o, i) { if (o.value === want) { sel.selectedIndex = i; } });
      ensureBox(total);
      if (box) {
        box.hidden = total <= min;
        text(count, q ? shown + ' of ' + total + ' models' : total + ' models');
      }
    }
    rebuild('');
  });

  // ── handle check: say whether a handle is free while it is typed ───────
  // On Welcome and the profile (0046). The server checks again on save, so
  // this is only a hint; without script the form still works.
  each($$('input[data-handle-check]'), function (input) {
    var out = $('[data-handle-status]', closest(input, '.field') || d);
    var current = attr(input, 'data-handle-current');
    var timer = null;
    var seq = 0;
    function show(msg, ok) {
      if (!out) { return; }
      text(out, msg);
      out.className = 'hint handle-status' + (msg ? (ok ? ' is-ok' : ' is-bad') : '');
    }
    function check() {
      var h = input.value.replace(/^\s+|\s+$/g, '').replace(/^@/, '').toLowerCase();
      if (!h || h === current) { show('', true); return; }
      var mine = ++seq;
      api('GET', '/settings/profile/handle-check?handle=' + enc(h), null, function (err, data) {
        if (mine !== seq || err || !data) { return; }
        show(data.message || '', !!data.available);
      });
    }
    on(input, 'input', function () {
      if (timer) { clearTimeout(timer); }
      timer = setTimeout(check, 300);
    });
  });

  // ── avatar editor: upload on choosing or dropping a file ───────────────
  each($$('[data-avatar-editor]'), function (box) {
    var form = $('[data-avatar-form]', box);
    var input = $('input[type="file"]', box);
    var previewWrap = $('[data-avatar-preview]', box);
    var preview = $('[data-avatar-preview] .avatar', box);
    var errBox = $('[data-avatar-error]', box);
    var status = $('[data-avatar-status]', box);
    var apiURL = attr(box, 'data-api');
    if (!form || !input || !preview || !apiURL || typeof window.FileReader !== 'function' || typeof XMLHttpRequest !== 'function') { return; }
    // The styled "Choose image" button and the picture stand in for the
    // native file control, and choosing a file uploads it.
    box.className += ' is-enhanced';
    var hint = status ? status.textContent : '';
    var before = preview.innerHTML;
    function setClass(name, onOff) {
      var re = new RegExp('\\s*' + name, 'g');
      box.className = box.className.replace(re, '') + (onOff ? ' ' + name : '');
    }
    function showError(msg) { text(errBox, msg || ''); if (errBox) { errBox.hidden = !msg; } }
    function setStatus(msg) { text(status, msg || hint); }
    function setImage(src) {
      var img = d.createElement('img');
      img.alt = '';
      img.src = src;
      preview.innerHTML = '';
      preview.appendChild(img);
    }
    function upload(file) {
      if (!file) { return; }
      showError('');
      if (file.size > 8 * 1024 * 1024) { showError('The image was not uploaded. It is larger than the 8 MB limit for avatars.'); return; }
      if (!/^image\/(png|jpeg|gif|webp)$/.test(file.type || '')) { showError('The image was not uploaded. Use a PNG, JPEG, GIF or WebP file.'); return; }
      var reader = new window.FileReader();
      reader.onload = function () { if (typeof reader.result === 'string') { setImage(reader.result); } };
      reader.readAsDataURL(file);
      var xhr = new XMLHttpRequest();
      xhr.open('PUT', apiURL);
      xhr.setRequestHeader('Content-Type', file.type);
      setClass('is-uploading', true);
      setStatus('Uploading ' + (file.name || 'the image') + '…');
      function finished() {
        setClass('is-uploading', false);
        input.value = '';
      }
      xhr.onload = function () {
        finished();
        if (xhr.status >= 200 && xhr.status < 300) {
          setStatus('Saved.');
          // The sidebar, messages and "Remove" pick it up on the next load.
          window.location.reload();
          return;
        }
        var msg = 'The upload failed (' + xhr.status + ').';
        try { msg = JSON.parse(xhr.responseText).error.message; } catch (e) {}
        preview.innerHTML = before;
        setStatus('');
        showError('The image was not uploaded. ' + msg.charAt(0).toUpperCase() + msg.slice(1));
      };
      xhr.onerror = function () {
        finished();
        preview.innerHTML = before;
        setStatus('');
        showError('Agora could not be reached. Check the connection and try again.');
      };
      xhr.send(file);
    }
    on(input, 'change', function () { upload(input.files && input.files[0]); });
    // Dropping an image on the picture uploads it too.
    on(previewWrap, 'dragover', function (e) { e.preventDefault(); setClass('is-dragging', true); });
    on(previewWrap, 'dragleave', function () { setClass('is-dragging', false); });
    on(previewWrap, 'drop', function (e) {
      e.preventDefault();
      setClass('is-dragging', false);
      var files = e.dataTransfer && e.dataTransfer.files;
      upload(files && files[0]);
    });
  });

  // ── the room ───────────────────────────────────────────────────────────
  var shell = $('#shell');
  var live = shell && attr(shell, 'data-live') === '1';
  var me = attr(shell, 'data-me');
  var meID = attr(shell, 'data-me-id');
  var room = attr(shell, 'data-room');
  var roomID = attr(shell, 'data-room-id');
  var threadID = attr(shell, 'data-thread');
  var pageKind = attr(shell, 'data-page');
  var mainList = $('[data-main-list]');
  var threadList = $('[data-thread-list]');
  var jumpRow = $('[data-jump-row]');
  var baseTitle = d.title;
  var unseen = 0;

  function atBottom(list) {
    return !list || list.scrollHeight - list.scrollTop - list.clientHeight < 48;
  }
  function toBottom(list) { if (list) { list.scrollTop = list.scrollHeight; } }

  // The tab shows how much arrived while it was hidden: a count in the
  // title and a dot on the favicon (in-app only; no push).
  var iconLink = $('link[rel="icon"]');
  var baseIcon = iconLink ? iconLink.href : '';
  var badgeIcon = '';
  var badgeOn = false;
  function setBadge(on) {
    badgeOn = on;
    if (!iconLink || !baseIcon) { return; }
    if (on && !badgeIcon) {
      // The same icon with a dot: fetch its SVG once and add a circle. (An
      // SVG used as an icon can't load another image, so it is inlined.)
      // data: images are allowed by the CSP.
      if (!hasFetch || badgeIcon === null) { return; }
      badgeIcon = null;
      window.fetch(baseIcon, { credentials: 'same-origin' }).then(function (res) { return res.text(); }).then(function (svg) {
        var i = svg.lastIndexOf('</svg>');
        if (i < 0) { return; }
        badgeIcon = 'data:image/svg+xml,' + enc(svg.slice(0, i) + '<circle cx="19" cy="5" r="5" fill="#ff3b30" stroke="#0a0d0b" stroke-width="1.5"/></svg>');
        setBadge(badgeOn);
      }, function () {});
      return;
    }
    var want = on ? badgeIcon : baseIcon;
    if (want && iconLink.href !== want) { iconLink.href = want; }
  }
  function setTitle() {
    d.title = (unseen > 0 ? '(' + unseen + ') ' : '') + baseTitle;
    setBadge(unseen > 0 && d.hidden);
  }

  // Start at the newest message, or at the one the address points to. A
  // list stays pinned to its newest message while images, fonts and the
  // window size settle, until the reader scrolls away from the bottom.
  (function () {
    var target = window.location.hash && /^#t?m-[0-9a-f-]+$/.test(window.location.hash) ? $(window.location.hash) : null;
    each([mainList, threadList], function (list) {
      if (!list) { return; }
      var pinned = !target;
      toBottom(list);
      function settle() { if (pinned) { toBottom(list); } }
      on(list, 'scroll', function () { pinned = atBottom(list); });
      // Images below the fold load late and grow the list.
      list.addEventListener('load', settle, true);
      on(window, 'load', settle);
      on(window, 'resize', settle);
      // An on-screen keyboard shrinks only the visual viewport.
      on(window.visualViewport, 'resize', settle);
      if (d.fonts && d.fonts.ready && d.fonts.ready.then) { d.fonts.ready.then(settle); }
      if (typeof window.ResizeObserver === 'function') {
        var ro = new window.ResizeObserver(settle);
        ro.observe(list);
        each(list.children, function (c) { ro.observe(c); });
        // Stop watching once the page has had time to settle.
        window.setTimeout(function () { ro.disconnect(); }, 10000);
      }
    });
    if (target && target.scrollIntoView) { target.scrollIntoView(false); }
  })();

  if (mainList) {
    on(mainList, 'scroll', function () {
      if (atBottom(mainList)) {
        if (jumpRow) { jumpRow.hidden = true; }
        if (!d.hidden) { unseen = 0; setTitle(); }
      }
    });
  }
  on($('[data-jump]'), 'click', function () {
    if (gapped()) { toLatest(); return; }
    toBottom(mainList);
    if (jumpRow) { jumpRow.hidden = true; }
    unseen = 0;
    setTitle();
  });

  // Mark the room read as messages arrive, at most once a second, and
  // only while the reader can see it.
  var readSeq = parseInt(attr(shell, 'data-last-seq'), 10) || 0;
  var readSent = readSeq;
  var readTimer = null;
  function markRead(seq) {
    if (gapped()) { return; }
    if (seq > readSeq) { readSeq = seq; }
    if (!roomID || pageKind !== 'chat' || d.hidden || readTimer || readSeq <= readSent) { return; }
    readTimer = window.setTimeout(function () {
      readTimer = null;
      var seqNow = readSeq;
      api('POST', '/api/v1/rooms/' + enc(roomID) + '/read', { seq: seqNow }, function (err) {
        if (!err) { readSent = seqNow; }
      });
    }, 1000);
  }
  on(d, 'visibilitychange', function () {
    if (!d.hidden) {
      markRead(readSeq);
      if (atBottom(mainList)) { unseen = 0; setTitle(); }
    }
  });

  // gapped: the main list shows an older stretch of the room (opened at a
  // search result), so new messages are not appended below it; the jump
  // button goes to the latest messages instead.
  function gapped() { return !!(mainList && mainList.hasAttribute('data-newer')); }
  function toLatest() {
    var a = $('[data-newer-link] a');
    window.location.href = a ? a.getAttribute('href') : '/r/' + enc(room);
  }

  // insertBySeq puts message items in seq order, after any "load earlier".
  function insertBySeq(list, items, seq) {
    var before = null;
    var msgs = $$('li.msg[data-seq]', list);
    for (var i = msgs.length - 1; i >= 0; i--) {
      if ((parseInt(attr(msgs[i], 'data-seq'), 10) || 0) > seq) { before = msgs[i]; } else { break; }
    }
    if (before) {
      // Keep a day separator directly above "before" with it.
      var prev = before.previousElementSibling;
      while (prev && (matches(prev, '.day') || matches(prev, '.new-line'))) { before = prev; prev = prev.previousElementSibling; }
    }
    each(items, function (n) { list.insertBefore(n, before); });
  }

  var inflight = {};

  // appendMessage fetches a new message's HTML and adds it to the right list.
  function appendMessage(id, seq, inThread) {
    var list = inThread ? threadList : mainList;
    if (!inThread && gapped()) {
      if (jumpRow) { jumpRow.hidden = false; }
      return;
    }
    if (!list || $((inThread ? '#tm-' : '#m-') + id) || inflight[id + inThread]) { return; }
    inflight[id + inThread] = true;
    var url = '/r/' + enc(room) + '/m/' + enc(id);
    url += inThread ? '?in=thread' : '?after_day=' + enc(attr(list, 'data-last-day'));
    getHTML(url, function (html) {
      delete inflight[id + inThread];
      if (!html || $((inThread ? '#tm-' : '#m-') + id)) { return; }
      var wasBottom = atBottom(list);
      remove($('[data-empty]', list));
      var items = nodes(html);
      insertBySeq(list, items, seq);
      each(items, function (n) {
        if (matches(n, 'li.msg') && attr(n, 'data-day')) { list.setAttribute('data-last-day', attr(n, 'data-day')); }
        if (matches(n, 'li.msg')) { reader.arrived(n, inThread); }
      });
      if (wasBottom) {
        toBottom(list);
      } else if (!inThread && jumpRow) {
        jumpRow.hidden = false;
      }
    });
  }

  // refreshMessage re-renders a message already on the page.
  function refreshMessage(id) {
    each([['#m-', false, mainList], ['#tm-', true, threadList]], function (spec) {
      var el = $(spec[0] + id);
      if (!el || !spec[2]) { return; }
      var url = '/r/' + enc(room) + '/m/' + enc(id) + (spec[1] ? '?in=thread' : '?bare=1');
      if (closest(el, '.thread-root')) { url = '/r/' + enc(room) + '/m/' + enc(id) + '?in=thread'; }
      getHTML(url, function (html) {
        var cur = $(spec[0] + id);
        if (!html || !cur) { return; }
        var parent = cur.parentNode;
        var notice = cur.nextElementSibling;
        if (notice && attr(notice, 'data-for') === id) { remove(notice); }
        each(nodes(html), function (n) {
          if (matches(n, '.day')) { return; }
          parent.insertBefore(n, cur);
          if (n.nodeType === 1) { reader.paint(n); }
        });
        remove(cur);
      });
    });
  }

  // ── reading aloud (0272) ───────────────────────────────────────────────
  // Listen reads a message with the server's voice (Mouthpiece), one part of
  // a few sentences after the other, or with the browser's own when the
  // server can't speak. One Audio element plays everything: an iPhone lets
  // it go on by itself once a tap has started it.
  var reader = (function () {
    var player = null, reading = '', turn = 0;
    var own = window.speechSynthesis && window.SpeechSynthesisUtterance ? window.speechSynthesis : null;
    var expects = null; // where the answer to a spoken message is awaited
    var primed = false;
    if (typeof window.Audio === 'function') { player = new window.Audio(); }

    function paint(root) {
      each($$('[data-listen]', root), function (b) {
        var is = attr(b, 'data-listen') === reading;
        b.hidden = !player;
        b.className = 'icon-btn msg-listen' + (is ? ' is-reading' : '');
        b.setAttribute('aria-pressed', is ? 'true' : 'false');
        b.title = is ? 'Stop reading' : 'Listen: a computer voice reads this message';
      });
    }
    function stop() {
      turn++;
      reading = '';
      if (player) {
        player.onended = player.onerror = player.onplaying = null;
        player.pause();
      }
      if (own) { own.cancel(); }
      paint();
    }
    // sayOwn reads what the page shows, without code, in the browser's voice.
    function sayOwn(id) {
      var el = $('#m-' + id + ' .msg-text') || $('#tm-' + id + ' .msg-text');
      if (!own || !el) { stop(); return; }
      el = el.cloneNode(true);
      each($$('pre, .msg-edited', el), remove);
      var words = el.textContent.replace(/\s+/g, ' ').replace(/^ | $/g, '');
      if (!words) { stop(); return; }
      var u = new window.SpeechSynthesisUtterance(words);
      if (/[\uac00-\ud7a3]/.test(words)) { u.lang = 'ko-KR'; }
      var mine = turn;
      u.onend = u.onerror = function () { if (mine === turn) { stop(); } };
      own.speak(u);
    }
    // play reads message id. alone: nobody pressed Listen, so when the
    // browser refuses, or the server can't, it stays quiet.
    function play(id, alone) {
      stop();
      if (!player) { return; }
      var mine = turn;
      reading = id;
      paint();
      var over = false;
      function failed(e) {
        if (over || mine !== turn) { return; }
        over = true;
        player.onended = player.onerror = player.onplaying = null;
        if (alone || (e && e.name === 'NotAllowedError')) { stop(); } else { sayOwn(id); }
      }
      function url(n) { return '/api/v1/messages/' + enc(id) + '/speech/' + n; }
      function part(n, src) {
        // The next part is made while this one plays, and not before: the
        // server makes one at a time. null is the end.
        var next = null;
        function more() {
          if (next) { return next; }
          next = window.fetch(url(n + 1), { credentials: 'same-origin' }).then(function (res) {
            if (res.status === 204) { return null; }
            if (!res.ok) { throw new Error('speech ' + res.status); }
            return res.blob();
          });
          next['catch'](function () {}); // seen when its turn comes
          return next;
        }
        player.onplaying = function () { if (mine === turn) { more(); } };
        player.onerror = failed;
        player.onended = function () {
          if (src.indexOf('blob:') === 0) { window.URL.revokeObjectURL(src); }
          more().then(function (sound) {
            if (mine !== turn) { return; }
            if (sound) { part(n + 1, window.URL.createObjectURL(sound)); } else { stop(); }
          }, function () {
            // Some of it was read; starting again in another voice would only confuse.
            if (mine === turn) { stop(); }
          });
        };
        player.src = src;
        var p = player.play();
        if (p && p['catch']) { p['catch'](function (e) { if (e && e.name !== 'AbortError') { failed(e); } }); }
      }
      part(0, url(0)); // no waiting before play(): it must count as the tap's
    }
    // prime starts the player with silence, in the tap that opens the
    // microphone, so that the answer may be played later without one.
    function prime() {
      if (primed || !player || !window.Blob || !window.URL) { return; }
      primed = true;
      var n = 800, b = new window.Uint8Array(44 + n), v = new window.DataView(b.buffer);
      var put = function (at, t) { for (var i = 0; i < t.length; i++) { b[at + i] = t.charCodeAt(i); } };
      put(0, 'RIFF'); v.setUint32(4, 36 + n, true); put(8, 'WAVEfmt '); v.setUint32(16, 16, true);
      v.setUint16(20, 1, true); v.setUint16(22, 1, true); v.setUint32(24, 8000, true); v.setUint32(28, 8000, true);
      v.setUint16(32, 1, true); v.setUint16(34, 8, true); put(36, 'data'); v.setUint32(40, n, true);
      for (var i = 44; i < b.length; i++) { b[i] = 128; }
      var src = window.URL.createObjectURL(new window.Blob([b], { type: 'audio/wav' }));
      player.onended = player.onerror = function () { window.URL.revokeObjectURL(src); };
      player.src = src;
      var p = player.play();
      if (p && p['catch']) { p['catch'](function () { primed = false; }); }
    }
    on(d, 'click', function (e) {
      var b = closest(e.target, '[data-listen]');
      if (!b) { return; }
      expects = null;
      var id = attr(b, 'data-listen');
      if (id === reading) { stop(); } else { play(id, false); }
    });
    on(window, 'pagehide', stop);
    paint();
    return {
      paint: paint, stop: stop, prime: prime,
      // expect: a spoken message was sent; the next answer there is read.
      expect: function (inThread) { expects = { inThread: inThread, until: Date.now() + 15 * 60 * 1000 }; },
      forget: function () { expects = null; },
      // arrived: li is a new message on the page.
      arrived: function (li, inThread) {
        paint(li);
        var b = $('[data-listen-agent]', li);
        if (!b || !expects || expects.inThread !== inThread) { return; }
        var late = Date.now() > expects.until;
        expects = null;
        if (!late && !d.hidden && !reading) { play(attr(b, 'data-listen'), true); }
      }
    };
  })();

  // ── load earlier messages ──────────────────────────────────────────────
  // A list shows its latest page; older pages load as the "Load earlier"
  // item nears the top (IntersectionObserver), one request at a time,
  // keeping the scroll position. The item's link stays for keyboard and
  // screen-reader users, and is a plain link without script.
  function earlierLoader(list, urlFor) {
    if (!list) { return; }
    var loading = false;
    var observer = null;
    function scrolls() {
      var o = window.getComputedStyle ? window.getComputedStyle(list).overflowY : '';
      return o === 'auto' || o === 'scroll';
    }
    function watch() {
      var li = $('[data-earlier]', list);
      if (observer && li) { observer.observe(li); }
    }
    function load(li) {
      var a = $('a', li);
      if (loading || !a || !hasFetch) { return; }
      loading = true;
      if (observer) { observer.unobserve(li); }
      a.setAttribute('aria-disabled', 'true');
      li.setAttribute('aria-busy', 'true');
      text(a, 'Loading…');
      getHTML(urlFor(attr(a, 'data-before')), function (html) {
        loading = false;
        if (html === null) {
          text(a, 'Load earlier messages');
          a.removeAttribute('aria-disabled');
          li.removeAttribute('aria-busy');
          return;
        }
        var oldHeight = list.scrollHeight;
        var oldTop = list.scrollTop;
        var items = nodes(html);
        var first = li.nextElementSibling;
        var hadFocus = d.activeElement === a;
        remove(li);
        var lastDay = '';
        each(items, function (n) {
          list.insertBefore(n, first);
          if (matches(n, 'li.msg')) { lastDay = attr(n, 'data-day'); reader.paint(n); }
        });
        // The page we already had may start with the same day's separator.
        if (first && matches(first, '.day') && attr(first, 'data-day') === lastDay) { remove(first); }
        list.scrollTop = oldTop + (list.scrollHeight - oldHeight);
        // A keyboard user who pressed the link stays on the next one.
        var next = $('[data-earlier] a', list) || $('[data-start]', list);
        if (hadFocus && next) {
          if (!next.hasAttribute('href')) { next.setAttribute('tabindex', '-1'); }
          next.focus({ preventScroll: true });
        }
        watch();
      });
    }
    on(list, 'click', function (e) {
      var a = closest(e.target, '[data-earlier] a');
      if (!a || !hasFetch) { return; }
      e.preventDefault();
      load(closest(a, '[data-earlier]'));
    });
    if ('IntersectionObserver' in window) {
      observer = new window.IntersectionObserver(function (entries) {
        each(entries, function (en) {
          if (en.isIntersecting && scrolls()) { load(en.target); }
        });
      }, { root: list, rootMargin: '600px 0px 0px 0px' });
      // After the list has been scrolled to its end.
      window.setTimeout(watch, 0);
    }
  }
  earlierLoader(mainList, function (before) {
    return '/r/' + enc(room) + '/messages?before=' + enc(before);
  });
  if (threadList) {
    earlierLoader(threadList, function (before) {
      return '/r/' + enc(room) + '/messages?before=' + enc(before) + '&thread=' + enc(attr(closest(threadList, '[data-thread-panel]'), 'data-thread-panel'));
    });
  }

  // ── composer ───────────────────────────────────────────────────────────
  var extTypes = {
    md: 'text/markdown', markdown: 'text/markdown', txt: 'text/plain', log: 'text/plain', csv: 'text/csv',
    diff: 'text/x-diff', patch: 'text/x-diff', json: 'application/json', yaml: 'application/yaml', yml: 'application/yaml',
    toml: 'application/toml', xml: 'application/xml', html: 'text/html', htm: 'text/html', css: 'text/css',
    js: 'text/javascript', go: 'text/plain', py: 'text/plain', rs: 'text/plain', c: 'text/plain', h: 'text/plain',
    swift: 'text/plain', sh: 'text/plain', ts: 'text/plain', pdf: 'application/pdf', zip: 'application/zip',
    gz: 'application/gzip', tgz: 'application/gzip', tar: 'application/x-tar', png: 'image/png', jpg: 'image/jpeg',
    jpeg: 'image/jpeg', gif: 'image/gif', webp: 'image/webp', heic: 'image/heic', svg: 'image/svg+xml',
    mp4: 'video/mp4', mov: 'video/quicktime', mp3: 'audio/mpeg', wav: 'audio/wav', bin: 'application/octet-stream'
  };
  function typeOf(file) {
    if (file.type) { return file.type; }
    var m = /\.([A-Za-z0-9]+)$/.exec(file.name || '');
    return (m && extTypes[m[1].toLowerCase()]) || 'application/octet-stream';
  }

  function chip(name, meta) {
    var el = d.createElement('span');
    el.className = 'file-chip is-uploading';
    el.innerHTML = '<span class="file-chip-icon"></span><span class="file-chip-main"><span class="file-chip-name"></span><span class="file-chip-meta"></span></span>' +
      '<button class="icon-btn icon-btn-sm" type="button"></button>';
    text($('.file-chip-name', el), name);
    text($('.file-chip-meta', el), meta);
    var icons = iconHTML();
    $('.file-chip-icon', el).innerHTML = icons.file;
    var btn = $('button', el);
    btn.innerHTML = icons.x;
    btn.setAttribute('aria-label', 'Remove ' + name);
    btn.title = 'Remove ' + name;
    return el;
  }

  // iconHTML borrows the inline icons the page already carries.
  var iconCache = null;
  function iconHTML() {
    if (iconCache) { return iconCache; }
    var x = $('[data-icon-x] svg');
    var file = $('[data-icon-file] svg');
    iconCache = {
      x: x ? x.outerHTML : '×',
      file: file ? file.outerHTML : ''
    };
    return iconCache;
  }

  // ── drafts ─────────────────────────────────────────────────────────────
  // Unsent text is kept in localStorage per reader, room and thread, so it
  // survives switching rooms and reloads. A draft is removed when it is sent
  // or emptied, and drafts untouched for 30 days are dropped.
  var draftPrefix = 'agora.draft.';
  var draftMaxAge = 30 * 24 * 3600 * 1000;
  function store() {
    try { return window.localStorage || null; } catch (e) { return null; }
  }
  function draftKey(roomID, threadID) {
    return draftPrefix + (meID || me || '') + '.' + roomID + '.' + (threadID || '');
  }
  function draftGet(key) {
    var ls = store();
    if (!ls) { return ''; }
    try {
      var v = JSON.parse(ls.getItem(key) || 'null');
      return v && typeof v.text === 'string' ? v.text : '';
    } catch (e) { return ''; }
  }
  var signedOut = false; // signing out: nothing is saved any more
  function draftSet(key, value) {
    var ls = store();
    if (!ls || signedOut) { return; }
    try {
      if (value.replace(/\s+/g, '')) {
        ls.setItem(key, JSON.stringify({ text: value, at: Date.now() }));
      } else {
        ls.removeItem(key);
      }
    } catch (e) {}
  }
  (function pruneDrafts() {
    var ls = store();
    if (!ls) { return; }
    try {
      var now = Date.now();
      var old = [];
      for (var i = 0; i < ls.length; i++) {
        var k = ls.key(i);
        if (k && k.indexOf(draftPrefix) === 0) {
          var v = null;
          try { v = JSON.parse(ls.getItem(k)); } catch (e) {}
          if (!v || typeof v.at !== 'number' || now - v.at > draftMaxAge) { old.push(k); }
        }
      }
      each(old, function (k) { ls.removeItem(k); });
    } catch (e) {}
  })();

  // ── @ completion ───────────────────────────────────────────────────────
  // Typing @ in a composer lists the room's members (people and agents);
  // Up/Down choose, Return or Tab inserts "@handle ", Esc closes. The list
  // is fetched once per room, on the first @.
  var memberCache = {};
  var mentionSeq = 0;
  // The @word being typed before the caret: same left boundary as
  // internal/mention (not after a letter, digit, _, ., @ or /).
  var mentionAtRE = /(^|[^A-Za-z0-9_.@\/])@([A-Za-z0-9_-]*)$/;

  // #room completion (0111): the same list, for the rooms the person is in
  // (the sidebar's data, so no request). A # counts at the start of a word,
  // never after a letter (C#, issue#12), in code, or as a Markdown heading
  // ("# " has no word after it).
  var mentionHashRE = /(^|[^A-Za-z0-9_.@\/#])#([A-Za-z0-9-]*)$/;
  function inCode(before) {
    if ((before.match(/^ {0,3}(```|~~~)/gm) || []).length % 2) { return true; }
    var line = before.slice(before.lastIndexOf('\n') + 1);
    return (line.match(/`/g) || []).length % 2 === 1;
  }
  function roomChoices() {
    var out = [];
    each(jumpRooms(), function (r) {
      if (!r.retired && r.slug) { out.push({ handle: r.slug, name: r.name || r.slug }); }
    });
    return out;
  }

  function roomMembers(slug, cb) {
    var c = memberCache[slug];
    if (c && c.list) { cb(c.list); return; }
    if (c) { c.waiting.push(cb); return; }
    c = memberCache[slug] = { list: null, waiting: [cb] };
    api('GET', '/api/v1/rooms/' + enc(slug) + '/members', null, function (err, data) {
      var list = [];
      if (!err && data && data.members) {
        each(data.members, function (m) {
          if (m.status && m.status !== 'active') { return; }
          if (!m.handle || m.handle === me) { return; }
          // A person's own short description (0103); an agent's is its role.
          list.push({ handle: m.handle, name: m.name || m.handle, agent: m.kind === 'agent', desc: m.kind === 'agent' ? '' : (m.description || '') });
        });
      } else {
        delete memberCache[slug]; // try again on the next @
      }
      if (memberCache[slug]) { memberCache[slug].list = list; }
      each(c.waiting, function (f) { f(list); });
    });
  }

  function matchMembers(list, q) {
    q = q.toLowerCase();
    var first = [], second = [];
    each(list, function (m) {
      var h = m.handle.toLowerCase(), n = m.name.toLowerCase();
      if (!q || h.indexOf(q) === 0) { first.push(m); return; }
      var words = n.split(/\s+/);
      for (var i = 0; i < words.length; i++) {
        if (words[i].indexOf(q) === 0) { second.push(m); return; }
      }
      if (h.indexOf(q) > 0) { second.push(m); }
    });
    return first.concat(second).slice(0, 8);
  }

  function setupMentions(form, ta, slug, changed) {
    if (!slug || !hasFetch) { return; }
    var listId = 'mention-list-' + (++mentionSeq);
    var box = d.createElement('ul');
    box.className = 'mention-list';
    box.id = listId;
    box.setAttribute('role', 'listbox');
    box.setAttribute('aria-label', 'Members to mention');
    var sigil = '@';
    box.hidden = true;
    var anchor = $('.composer-box', form) || form;
    anchor.insertBefore(box, anchor.firstChild);
    ta.setAttribute('aria-autocomplete', 'list');
    ta.setAttribute('aria-controls', listId);
    ta.setAttribute('aria-expanded', 'false');
    var items = [], active = 0, start = -1;

    function close() {
      box.hidden = true;
      items = [];
      start = -1;
      ta.setAttribute('aria-expanded', 'false');
      ta.removeAttribute('aria-activedescendant');
    }
    function highlight(i) {
      active = i;
      each(box.children, function (li, j) {
        li.className = 'mention-item' + (j === i ? ' is-active' : '');
        li.setAttribute('aria-selected', j === i ? 'true' : 'false');
      });
      if (box.children[i]) { ta.setAttribute('aria-activedescendant', box.children[i].id); }
    }
    function pick(i) {
      var m = items[i];
      if (!m || start < 0) { return; }
      var pos = ta.selectionStart;
      var insert = sigil + m.handle + ' ';
      ta.value = ta.value.slice(0, start) + insert + ta.value.slice(pos);
      var caret = start + insert.length;
      ta.setSelectionRange(caret, caret);
      close();
      changed();
    }
    function render(found) {
      items = found;
      box.innerHTML = '';
      if (!found.length) { close(); return; }
      each(found, function (m, i) {
        var li = d.createElement('li');
        li.id = listId + '-' + i;
        li.setAttribute('role', 'option');
        var name = d.createElement('span');
        name.className = 'mention-item-name';
        text(name, m.name);
        var handle = d.createElement('span');
        handle.className = 'mention-item-handle';
        text(handle, sigil + m.handle);
        li.appendChild(name);
        li.appendChild(handle);
        if (m.agent) {
          var tag = d.createElement('span');
          tag.className = 'via';
          text(tag, 'agent');
          li.appendChild(tag);
        }
        if (m.desc) {
          var desc = d.createElement('span');
          desc.className = 'mention-item-desc';
          text(desc, m.desc);
          li.title = m.desc;
          li.appendChild(desc);
        }
        // mousedown, so the textarea keeps focus.
        on(li, 'mousedown', function (e) { e.preventDefault(); pick(i); });
        box.appendChild(li);
      });
      box.hidden = false;
      ta.setAttribute('aria-expanded', 'true');
      highlight(0);
    }
    function update() {
      var pos = ta.selectionStart;
      if (pos !== ta.selectionEnd) { close(); return; }
      var before = ta.value.slice(0, pos);
      var m = mentionAtRE.exec(before);
      var hash = false;
      if (!m) {
        m = mentionHashRE.exec(before);
        if (!m || inCode(before)) { close(); return; }
        hash = true;
      }
      var at = pos - m[2].length - 1;
      sigil = hash ? '#' : '@';
      box.setAttribute('aria-label', hash ? 'Rooms to link' : 'Members to mention');
      var show = function (list) {
        // The text may have changed while the list loaded.
        var cur = ta.value.slice(0, ta.selectionStart);
        var now = (hash ? mentionHashRE : mentionAtRE).exec(cur);
        if (!now || ta.selectionStart - now[2].length - 1 !== at) { return; }
        start = at;
        render(matchMembers(list, now[2]));
      };
      if (hash) { show(roomChoices()); } else { roomMembers(slug, show); }
    }

    on(ta, 'input', update);
    on(ta, 'click', update);
    on(ta, 'keyup', function (e) {
      if (e.key === 'ArrowLeft' || e.key === 'ArrowRight' || e.key === 'Home' || e.key === 'End') { update(); }
    });
    on(ta, 'blur', function () { window.setTimeout(close, 100); });
    on(ta, 'keydown', function (e) {
      if (box.hidden || !items.length || e.isComposing || e.keyCode === 229) { return; }
      var k = e.key;
      if (k === 'ArrowDown' || k === 'Down') {
        e.preventDefault();
        highlight((active + 1) % items.length);
      } else if (k === 'ArrowUp' || k === 'Up') {
        e.preventDefault();
        highlight((active - 1 + items.length) % items.length);
      } else if ((k === 'Enter' && !e.metaKey && !e.ctrlKey && !e.shiftKey) || (k === 'Tab' && !e.shiftKey)) {
        e.preventDefault();
        e.stopImmediatePropagation();
        pick(active);
      } else if (k === 'Escape' || k === 'Esc') {
        e.preventDefault();
        e.stopImmediatePropagation();
        close();
      }
    });
  }

  // sendKeyWatchers re-read each composer's send key after prefs.updated.
  var sendKeyWatchers = [];
  // voiceWatchers re-read each composer's voice language: after another
  // composer of the same room picked one, or after prefs.updated (0120).
  var voiceWatchers = [];

  function setupComposer(form) {
    var ta = $('textarea', form);
    var filesBox = $('[data-files]', form);
    var fileInput = $('[data-file-input]', form);
    var sendBtn = $('[data-send]', form);
    var errBox = $('[data-composer-error]', form);
    var formRoom = attr(form, 'data-room');
    var formThread = attr(form, 'data-thread');
    var uploads = [];
    var sending = false;
    var wantSend = false;
    var draft = formRoom ? draftKey(formRoom, formThread) : '';

    // Restore the unsent text, unless the server sent the form back with
    // text of its own (a failed plain post).
    if (draft) {
      if (ta.value) {
        draftSet(draft, ta.value);
      } else {
        ta.value = draftGet(draft);
      }
      on(ta, 'input', function () { draftSet(draft, ta.value); });
      on(window, 'pagehide', function () { draftSet(draft, ta.value); });
    }
    setupMentions(form, ta, formRoom, function () {
      grow();
      if (draft) { draftSet(draft, ta.value); }
    });

    function showError(msg) {
      if (!errBox) { return; }
      text(errBox, msg || '');
      errBox.hidden = !msg;
    }

    function grow() {
      ta.style.height = 'auto';
      ta.style.height = Math.min(ta.scrollHeight + 2, Math.round(visibleHeight() * 0.4)) + 'px';
    }
    on(ta, 'input', grow);
    if (ta.value) { grow(); }

    // The send key is the person's setting (Settings → Profile): on a
    // keyboard "mod" (Cmd or Ctrl+Return, the default), "enter" (Return;
    // Shift+Return adds a line), "shift" or "alt"; on a touch screen
    // "button" (Return adds a line, the Send button sends) or "enter".
    var mac = /Mac|iPhone|iPad|iPod/.test(navigator.platform || navigator.userAgent || '');
    var touch = !!(window.matchMedia && window.matchMedia('(hover: none) and (pointer: coarse)').matches);
    var sendKey = 'mod';
    function readSendKey() {
      sendKey = touch ? (attr(form, 'data-send-key-touch') || 'button') : (attr(form, 'data-send-key') || 'mod');
    }
    readSendKey();
    function sends(e) {
      var enter = e.key === 'Enter' || e.keyCode === 13;
      if (!enter || e.isComposing || e.keyCode === 229) { return false; }
      var mod = e.metaKey || e.ctrlKey;
      switch (sendKey) {
        case 'enter': return !mod && !e.shiftKey && !e.altKey;
        case 'shift': return e.shiftKey && !mod && !e.altKey;
        case 'alt': return e.altKey && !mod && !e.shiftKey;
        case 'mod': return mod && !e.shiftKey && !e.altKey;
      }
      return false; // "button": Return adds a line
    }
    on(ta, 'keydown', function (e) {
      if (!sends(e)) { return; }
      e.preventDefault();
      submit();
    });
    // Esc clears the text (attachments stay). Esc again on the empty box,
    // or Cmd+Z, brings it back. The @ list, when open, takes Esc first.
    var hint = $('.composer-hint', form);
    var hintHTML = '';
    function keyHint() {
      if (!hint) { return; }
      var k = function (t) { return '<kbd>' + t + '</kbd>'; };
      var html = {
        mod: k(mac ? '\u2318' : 'Ctrl') + k('Return') + ' to send',
        enter: k('Return') + ' to send \u00b7 ' + k('Shift') + k('Return') + ' for a new line',
        shift: k('Shift') + k('Return') + ' to send',
        alt: k(mac ? '\u2325' : 'Alt') + k('Return') + ' to send'
      }[sendKey];
      if (html) { hint.innerHTML = html; }
      hintHTML = hint.innerHTML;
    }
    keyHint();
    // The setting changed elsewhere (another tab, or an agent the person
    // asked): the stream's prefs.updated sets the attributes, then this.
    sendKeyWatchers.push(function () { readSendKey(); keyHint(); });
    var cleared = '';
    var hintTimer = null;
    function showHint(msg) {
      if (!hint) { return; }
      if (hintTimer) { window.clearTimeout(hintTimer); hintTimer = null; }
      if (!msg) { hint.innerHTML = hintHTML; return; }
      text(hint, msg);
      hintTimer = window.setTimeout(function () { hintTimer = null; hint.innerHTML = hintHTML; }, 4000);
    }
    function replaceText(value) {
      // Through the editing commands where they work, so Cmd+Z can undo.
      ta.focus();
      ta.select();
      var ok = false;
      try {
        ok = value ? d.execCommand('insertText', false, value) : d.execCommand('delete');
      } catch (e) { ok = false; }
      if (!ok || ta.value !== value) {
        ta.value = value;
        var ev;
        try { ev = new Event('input', { bubbles: true }); } catch (e2) { ev = d.createEvent('Event'); ev.initEvent('input', true, false); }
        ta.dispatchEvent(ev);
      }
      grow();
    }
    on(ta, 'keydown', function (e) {
      if (!(e.key === 'Escape' || e.key === 'Esc' || e.keyCode === 27) || e.isComposing || e.keyCode === 229) { return; }
      if (ta.value) {
        e.stopPropagation();
        cleared = ta.value;
        replaceText('');
        showHint('Cleared. Press Esc again to restore.');
      } else if (cleared) {
        e.stopPropagation();
        replaceText(cleared);
        cleared = '';
        showHint('');
      }
    });
    on(ta, 'input', function () {
      if (ta.value && cleared) { cleared = ''; showHint(''); }
      if (voiceCtl) { voiceCtl.edited(); }
    });

    var transcribing = 0; // voice messages still being turned into text (0120)
    var voiceCtl = null; // the voice controls, when the composer has them
    var spoken = false; // the text in the box was said, not typed
    var voiceBusy = false; // recording: nothing is sent until it stops
    function pending() {
      if (transcribing > 0) { return true; }
      for (var i = 0; i < uploads.length; i++) { if (uploads[i].state === 'uploading') { return true; } }
      return false;
    }

    function refreshFiles() {
      filesBox.hidden = uploads.length === 0;
    }

    // removeUpload takes a file off the message: its chip's ✕, or a voice
    // clip with no speech in it (0120).
    function removeUpload(up) {
      if (up.state === 'removed') { return; }
      if (up.xhr) { try { up.xhr.abort(); } catch (e) {} }
      if (up.id) { api('DELETE', '/api/v1/assets/' + enc(up.id), null, function () {}); }
      up.state = 'removed';
      var i = uploads.indexOf(up);
      if (i >= 0) { uploads.splice(i, 1); }
      remove(up.el);
      refreshFiles();
      if (voiceCtl) { voiceCtl.removed(up); }
      if (wantSend && !pending()) { submit(); }
    }

    function addFile(file, onReady) {
      var type = typeOf(file);
      var up = { file: file, type: type, state: 'uploading', id: '', el: chip(file.name, type + ' · ' + humanSize(file.size) + ' · uploading') };
      uploads.push(up);
      filesBox.appendChild(up.el);
      refreshFiles();
      on($('button', up.el), 'click', function () { removeUpload(up); });
      function fail(msg) {
        up.state = 'failed';
        up.el.className = 'file-chip is-failed';
        text($('.file-chip-meta', up.el), msg);
        wantSend = false;
        showError('A file was not uploaded: ' + file.name + '. ' + msg + ' Remove it to send without it.');
      }
      if (file.size === 0) { fail('The file is empty.'); return; }
      api('POST', '/api/v1/rooms/' + enc(formRoom) + '/assets', { filename: file.name, content_type: type, size: file.size }, function (err, data) {
        if (up.state === 'removed') { return; }
        if (err || !data || !data.asset) { fail(err ? err.message : 'The upload could not start.'); return; }
        var asset = data.asset;
        up.id = asset.id;
        var xhr = new XMLHttpRequest();
        up.xhr = xhr;
        xhr.open('PUT', '/api/v1/assets/' + enc(asset.id) + '/content');
        xhr.setRequestHeader('Content-Type', asset.content_type);
        if (xhr.upload) {
          xhr.upload.onprogress = function (ev) {
            if (ev.lengthComputable) {
              text($('.file-chip-meta', up.el), asset.content_type + ' · ' + humanSize(file.size) + ' · ' + Math.floor(ev.loaded * 100 / ev.total) + '%');
            }
          };
        }
        xhr.onload = function () {
          up.xhr = null;
          if (up.state === 'removed') { return; }
          if (xhr.status >= 200 && xhr.status < 300) {
            up.state = 'ready';
            up.el.className = 'file-chip';
            text($('.file-chip-meta', up.el), asset.content_type + ' · ' + humanSize(file.size));
            if (onReady) { onReady(up); }
            if (wantSend && !pending()) { submit(); }
            return;
          }
          var msg = 'The upload failed (' + xhr.status + ').';
          try { msg = JSON.parse(xhr.responseText).error.message; } catch (e) {}
          up.id = '';
          fail(msg.charAt(0).toUpperCase() + msg.slice(1));
        };
        xhr.onerror = function () { up.xhr = null; fail('The connection dropped during the upload.'); };
        xhr.send(file);
      });
    }

    on(fileInput, 'change', function () {
      if (!hasFetch) { return; }
      each(fileInput.files, function (f) { addFile(f); });
      fileInput.value = '';
      showError('');
    });

    // ── voice messages (0120) ──
    // The microphone button records a clip, attaches it like any file, and
    // asks the server (Earshot) for its text, which lands in the box to
    // check before sending: people and agents then read it as a message.
    // The language is the room's choice on this device, else the person's
    // voice_language preference (form[data-voice-lang]), else Auto.
    var voice = $('[data-voice]', form);
    // Hands-free (0271), it ends when the person stops talking: see listen().
    if (voice && hasFetch && navigator.mediaDevices && navigator.mediaDevices.getUserMedia && (window.MediaRecorder || window.AudioWorkletNode)) {
      voiceCtl = setupVoice(voice);
    }
    function setupVoice(box) {
      var btn = $('[data-voice-btn]', box);
      var btnLabel = $('[data-voice-btn-label]', box);
      var cancelBtn = $('[data-voice-cancel]', box);
      var retryBtn = $('[data-voice-retry]', box);
      var chipEl = $('[data-voice-chip]', box);
      var chipLabel = $('[data-voice-lang-label]', box);
      var langSel = $('select[data-voice-lang]', box);
      var allGroup = $('[data-voice-all]', box);
      var status = $('[data-voice-status]', box);
      var live = $('[data-voice-live]', box);
      var langKey = 'agora.voice-lang.' + formRoom;
      var recentKey = 'agora.voice-lang.recent';
      var store = null;
      try { store = window.localStorage || null; } catch (e) {}
      function load(k) { if (!store) { return ''; } try { return store.getItem(k) || ''; } catch (e) { return ''; } }
      function save(k, v) { if (store) { try { store.setItem(k, v); } catch (e) {} } }
      function known(code) {
        if (code === 'auto') { return true; }
        for (var i = 0; i < allGroup.children.length; i++) { if (allGroup.children[i].value === code) { return true; } }
        return false;
      }
      function names(code) {
        for (var i = 0; i < allGroup.children.length; i++) {
          var o = allGroup.children[i];
          if (o.value === code) { return { native: attr(o, 'data-native'), english: attr(o, 'data-english') }; }
        }
        var up = (code || '').toUpperCase();
        return { native: up, english: up };
      }
      function pref() { var p = attr(form, 'data-voice-lang') || 'auto'; return known(p) ? p : 'auto'; }
      // effectiveLang: the room's choice ('' from an older build is unset;
      // 'auto' is a real choice), else the preference, else Auto.
      function effectiveLang() {
        var v = load(langKey);
        return v && known(v) ? v : pref();
      }
      // The "Yours" group: the preference, this room's choice and the last
      // three languages used on this device.
      function buildYours() {
        var old = $('[data-voice-yours]', langSel);
        if (old) { remove(old); }
        var codes = [];
        var add = function (c) { if (c && c !== 'auto' && known(c) && codes.indexOf(c) < 0) { codes.push(c); } };
        add(pref());
        add(load(langKey));
        each(load(recentKey).split(','), add);
        if (!codes.length) { return; }
        var g = d.createElement('optgroup');
        g.label = 'Yours';
        g.setAttribute('data-voice-yours', '');
        each(codes, function (c) {
          var o = d.createElement('option');
          o.value = c;
          o.lang = c;
          text(o, names(c).native);
          g.appendChild(o);
        });
        langSel.insertBefore(g, allGroup);
      }
      // The remembered language is a setting, not unsaved input: make it
      // the select's default, so the tab still counts as idle for a reload
      // onto a new build (0080).
      function settle() { each(langSel.options, function (o) { o.defaultSelected = o.selected; }); }
      function showLang(code) {
        buildYours();
        langSel.value = code;
        if (langSel.value !== code) { langSel.value = 'auto'; }
        settle();
        var auto = langSel.value === 'auto';
        text(chipLabel, auto ? 'Auto' : names(langSel.value).native);
        if (auto) { chipLabel.removeAttribute('lang'); } else { chipLabel.lang = langSel.value; }
      }
      function setLang(code, fromUser) {
        showLang(code);
        if (!fromUser) { return; }
        save(langKey, code);
        if (code !== 'auto') {
          var rec_ = load(recentKey).split(',').filter(function (c) { return c && c !== code; });
          rec_.unshift(code);
          save(recentKey, rec_.slice(0, 3).join(','));
          // The first language picked becomes the person's preference, so
          // it is there on their other devices and rooms.
          if (pref() === 'auto') {
            each($$('form[data-composer][data-voice-lang]'), function (f) { f.setAttribute('data-voice-lang', code); });
            api('PATCH', '/api/v1/me/prefs', { voice_language: code }, function () {});
          }
        }
        buildYours();
        settle();
        each(voiceWatchers, function (w) { if (w.room === formRoom && w.form !== form) { w.refresh(); } });
        if (state === 'review') { redo(); }
      }
      on(langSel, 'change', function () { setLang(langSel.value, true); });
      voiceWatchers.push({ room: formRoom, form: form, refresh: function () { if (state !== 'recording') { showLang(effectiveLang()); } } });

      var maxMs = 5 * 60 * 1000, warnMs = 4.5 * 60 * 1000;
      var rec = null, stream = null, chunks = [], started = 0, tick = null;
      var discarded = false, hitLimit = false;
      var state = 'idle';
      var job = null; // the clip being uploaded, transcribed or checked
      var ears = null; // talking hands-free: what window.agoraListen returned
      var deaf = false; // no sound ever came that way here: record instead
      box.hidden = false;
      showLang(effectiveLang());

      function say(s) {
        // Cleared first, so the same sentence twice is still announced.
        text(live, '');
        if (s) { window.setTimeout(function () { text(live, s); }, 60); }
      }
      function setStatus(s, cls) {
        status.className = 'composer-voice-status' + (cls ? ' ' + cls : '');
        text(status, s || '');
      }
      // setState: idle | recording | uploading | transcribing | review | error.
      function setState(name, detail) {
        state = name;
        detail = detail || {};
        var recording = name === 'recording', busy = name === 'uploading' || name === 'transcribing';
        btn.className = recording ? 'icon-btn is-recording' : 'icon-btn';
        btn.setAttribute('aria-pressed', recording ? 'true' : 'false');
        btn.title = recording ? (ears ? 'Stop listening' : 'Stop recording') : 'Record a voice message';
        text(btnLabel, btn.title);
        btn.disabled = busy;
        chipEl.hidden = recording;
        langSel.disabled = busy;
        chipEl.className = 'voice-lang' + (busy ? ' is-disabled' : '');
        cancelBtn.hidden = !recording;
        retryBtn.hidden = !(name === 'error' && detail.retry);
        voiceBusy = recording;
        if (!sending) { sendBtn.disabled = recording; }
        if (name === 'recording') {
          setStatus('');
        } else if (busy) {
          // On a phone the Send label already says it while a send waits.
          var s = name === 'uploading' ? (hitLimit ? 'Stopped at 5:00' : 'Uploading…') : 'Transcribing…';
          setStatus(wantSend ? '' : s);
        } else if (name === 'review') {
          setStatus(detail.heard ? 'Heard as ' + detail.heard : 'Check the text');
        } else {
          setStatus('');
        }
        if (detail.say !== undefined) { say(detail.say); }
      }
      function clock() {
        var ms = Date.now() - started;
        var s = Math.floor(ms / 1000);
        var t = Math.floor(s / 60) + ':' + ('0' + (s % 60)).slice(-2) + ' / 5:00';
        status.className = 'composer-voice-status is-recording' + (ms >= warnMs ? ' is-near-limit' : '');
        status.innerHTML = '<span class="voice-dot">●</span> ';
        status.appendChild(d.createTextNode(t));
        if (ms >= maxMs && !ears) { hitLimit = true; stop(); }
      }
      // Safari records MP4 (AAC); Chrome and Firefox record WebM (Opus).
      function pickType() {
        var types = ['audio/mp4', 'audio/webm;codecs=opus', 'audio/webm', 'audio/ogg;codecs=opus'];
        for (var i = 0; i < types.length; i++) {
          if (window.MediaRecorder.isTypeSupported && window.MediaRecorder.isTypeSupported(types[i])) { return types[i]; }
        }
        return '';
      }
      function failIdle(msg) {
        setState('error');
        showError(msg);
        if (!d.activeElement || d.activeElement === d.body) { btn.focus(); }
      }
      // denied says why the microphone didn't open, by the error's name.
      function denied(n) {
        if (n === 'NotFoundError' || n === 'OverconstrainedError' || n === 'DevicesNotFoundError') {
          failIdle('No microphone was found.');
        } else {
          failIdle("Agora can't use the microphone. Allow microphone access for this site in the browser's settings, then press the microphone again.");
        }
      }
      function mode() { return attr(form, 'data-voice-end') || 'send'; }
      // listen writes down what the person says while they say it. A pause
      // ends it, and the message is sent, unless they want to check the
      // words first, touched the text, or some of it was lost.
      function listen() {
        var lang = effectiveLang(), code = lang === 'auto' ? '' : lang;
        var check = mode() !== 'send', inserted = '', heard = '', before = ta.value;
        var me = null;
        // Sent by itself only if nothing else was waiting in the box.
        if (before.replace(/\s+/g, '') || uploads.length) { check = true; }
        function off() {
          if (tick) { window.clearInterval(tick); tick = null; }
          ears = null;
          if (me.writing) { me.writing = false; transcribing--; }
        }
        btn.disabled = true;
        me = {
          writing: false,
          touched: function () { check = true; },
          cancel: function () {
            me.ctl.cancel();
            off();
            // Takes its words out again, if they are still as they were put.
            if (inserted && ta.value === before + inserted) { ta.value = before; grow(); if (draft) { draftSet(draft, ta.value); } }
            setState('idle', { say: 'Discarded.' });
            btn.focus();
          }
        };
        ears = me;
        me.ctl = window.agoraListen({
          url: function () { return '/api/v1/rooms/' + enc(formRoom) + '/hear' + (code ? '?language=' + enc(code) : ''); },
          automatic: true, wait: parseInt(attr(form, 'data-voice-wait'), 10) || 250,
          onStart: function () {
            started = Date.now();
            setState('recording', { say: 'Listening. Stop talking when you are done.' });
            clock();
            tick = window.setInterval(clock, 500);
          },
          onStop: function () {
            if (tick) { window.clearInterval(tick); tick = null; }
            me.writing = true;
            transcribing++;
            setState('transcribing', { say: 'Transcribing.' });
          },
          onWords: function (words, language) {
            var cur = ta.value;
            var add = (cur && !/\s$/.test(cur) ? ' ' : '') + words;
            ta.value = cur + add;
            inserted += add;
            heard = language;
            grow();
            if (draft) { draftSet(draft, ta.value); }
          },
          onEnd: function (e) {
            var stopped = state === 'transcribing';
            off();
            var lost = 'Some of what you said was not written down. Check the text, or say it again.';
            if (e.why === 'silent') {
              // This browser gives no sound to pages this way.
              deaf = true;
              failIdle('No sound came from the microphone. Press it again to record instead.');
            } else if (e.why === 'NotAllowedError' || /Error$/.test(e.why)) {
              denied(e.why);
            } else if (!inserted) {
              if (e.why === 'no_speech' || e.why === 'cut' || e.why === 'asked') {
                failIdle('No speech was heard. Press the microphone and speak, closer to it.');
              } else if (e.why === 'microphone') {
                failIdle('The microphone stopped.');
              } else {
                failIdle('Transcription is unavailable right now. Try again in a moment, or type.');
              }
            } else if (!e.complete) {
              failIdle(lost);
            } else if (!check && (e.why === 'pause' || e.why === 'asked')) {
              setState('idle', { say: 'Sending.' });
              spoken = true;
              submit();
            } else {
              spoken = true;
              setState('review', { heard: lang === 'auto' && heard ? names(heard).native : '', say: 'What you said is in the message. Check it, then send.' });
              if (!touch && stopped) { ta.focus(); }
            }
          }
        });
      }
      function start() {
        showError('');
        if (job || state === 'review') { leaveReview(); }
        reader.stop(); // or the microphone hears it
        reader.forget();
        if (attr(form, 'data-voice-replies') === 'on') { reader.prime(); }
        if (window.agoraListen && !deaf && (mode() !== 'tap' || !window.MediaRecorder)) { listen(); return; }
        if (!window.MediaRecorder) { failIdle('This browser cannot record audio.'); return; }
        navigator.mediaDevices.getUserMedia({ audio: true }).then(function (s) {
          stream = s;
          chunks = [];
          discarded = false;
          hitLimit = false;
          var type = pickType();
          try {
            rec = type ? new window.MediaRecorder(s, { mimeType: type }) : new window.MediaRecorder(s);
          } catch (e) {
            release();
            failIdle('This browser cannot record audio.');
            return;
          }
          rec.ondataavailable = function (ev) { if (ev.data && ev.data.size) { chunks.push(ev.data); } };
          rec.onstop = finish;
          rec.start(1000);
          started = Date.now();
          setState('recording', { say: 'Recording. Press the microphone again to stop.' });
          clock();
          tick = window.setInterval(clock, 500);
        })['catch'](function (e) {
          denied(e && e.name);
        });
      }
      function release() {
        if (stream) { each(stream.getTracks(), function (t) { t.stop(); }); }
        stream = null;
      }
      function stop() {
        if (tick) { window.clearInterval(tick); tick = null; }
        if (rec && rec.state !== 'inactive') { rec.stop(); }
      }
      // cancel stops and throws the clip away: nothing is uploaded.
      function cancel() {
        if (!rec) { return; }
        discarded = true;
        stop();
      }
      function finish() {
        release();
        var type = ((rec && rec.mimeType) || chunks.length && chunks[0].type || 'audio/webm').split(';')[0];
        var ms = Date.now() - started;
        rec = null;
        if (discarded) {
          chunks = [];
          discarded = false;
          setState('idle', { say: 'Recording discarded.' });
          btn.focus();
          return;
        }
        if (!chunks.length || ms < 500) {
          chunks = [];
          failIdle('Nothing was recorded. Press the microphone, speak, then press it again.');
          return;
        }
        var blob = new window.Blob(chunks, { type: type });
        chunks = [];
        var ext = type === 'audio/mp4' ? 'm4a' : type === 'audio/ogg' ? 'ogg' : 'webm';
        var dt = new Date();
        var name = 'voice-' + dt.getFullYear() + ('0' + (dt.getMonth() + 1)).slice(-2) + ('0' + dt.getDate()).slice(-2) + '-' +
          ('0' + dt.getHours()).slice(-2) + ('0' + dt.getMinutes()).slice(-2) + ('0' + dt.getSeconds()).slice(-2) + '.' + ext;
        var file;
        try { file = new window.File([blob], name, { type: type }); } catch (e) { blob.name = name; file = blob; }
        var j = { file: file, up: null, busy: true, inserted: '' };
        job = j;
        transcribing++;
        setState('uploading', { say: hitLimit ? 'Recording stopped at the 5 minute limit.' : 'Recording stopped. Uploading.' });
        addFile(file, function (up) { j.up = up; transcribe(j); });
        // An upload that fails or is removed never calls transcribe.
        window.setTimeout(function check() {
          if (j.up) { return; }
          var up = null;
          for (var i = 0; i < uploads.length; i++) { if (uploads[i].file === file) { up = uploads[i]; } }
          if (!up || up.state === 'failed' || up.state === 'removed') {
            endJob(j);
            if (job === j) { job = null; setState('idle'); }
            return;
          }
          window.setTimeout(check, 500);
        }, 500);
      }
      function endJob(j) {
        if (!j.busy) { return; }
        j.busy = false;
        transcribing--;
      }
      // Errors cancel a queued send: nothing goes out without its text.
      function dropSend() {
        if (!wantSend) { return; }
        wantSend = false;
        text(sendBtn.lastChild, 'Send');
      }
      function transcribe(j) {
        if (!j.busy) { j.busy = true; transcribing++; }
        var lang = effectiveLang();
        showError('');
        setState('transcribing', { say: 'Transcribing.' });
        api('POST', '/api/v1/assets/' + enc(j.up.id) + '/transcribe', { language: lang === 'auto' ? '' : lang }, function (err, data, code) {
          endJob(j);
          if (job !== j || j.up.state === 'removed') { if (wantSend && !pending()) { submit(); } return; }
          var ecode = data && data.error && data.error.code;
          if (!err && data && data.text) {
            var cur = ta.value.replace(/\s+$/, '');
            var next = cur ? cur + '\n' + data.text : data.text;
            j.inserted = next.slice(cur.length);
            spoken = true;
            ta.value = next;
            grow();
            if (draft) { draftSet(draft, ta.value); }
            var heard = '', heardEn = '';
            if (lang === 'auto' && data.language) { heard = names(data.language).native; heardEn = names(data.language).english; }
            setState('review', { heard: heard, say: 'Transcript added to the message.' + (heardEn ? ' Heard as ' + heardEn + '.' : '') + ' Check it, then send.' });
            var a = d.activeElement;
            if (!touch && (!a || a === d.body || a === btn)) {
              ta.focus();
              try { ta.setSelectionRange(ta.value.length, ta.value.length); } catch (e) {}
            }
            if (wantSend && !pending()) { submit(); }
            return;
          }
          dropSend();
          if (!err) {
            job = null;
            failIdle('No text came back. The recording is still attached.');
          } else if (ecode === 'no_speech') {
            job = null;
            removeUpload(j.up);
            failIdle('No speech was heard, so nothing was added. Try again, closer to the microphone.');
          } else if (ecode === 'too_large' || code === 413) {
            job = null;
            failIdle('The recording is too long to transcribe. It is still attached.');
          } else if (ecode === 'unsupported_media' || code === 415) {
            job = null;
            failIdle("The recording's format could not be read. It is still attached.");
          } else if (!code || code === 501 || code === 502 || code === 503 || code === 504 || ecode === 'voice_unavailable' || ecode === 'voice_off') {
            setState('error', { retry: true });
            showError('Transcription is unavailable right now. The recording is still attached: try again, or send it as it is.');
            if (!d.activeElement || d.activeElement === d.body) { btn.focus(); }
          } else {
            job = null;
            failIdle((err.message || 'The recording was not transcribed.') + ' The recording is still attached.');
          }
        });
      }
      // redo transcribes the same clip again in the newly chosen language,
      // replacing the inserted text, if it is still untouched.
      function redo() {
        var j = job;
        if (!j || !j.up || !j.inserted) { return; }
        var v = ta.value;
        if (v.slice(v.length - j.inserted.length) !== j.inserted) { leaveReview(); return; }
        ta.value = v.slice(0, v.length - j.inserted.length);
        j.inserted = '';
        grow();
        if (draft) { draftSet(draft, ta.value); }
        transcribe(j);
      }
      function leaveReview() {
        job = null;
        if (state === 'review' || state === 'error') { setState('idle'); }
      }
      on(btn, 'click', function () {
        if (ears) { if (ears.ctl) { ears.ctl.finish(); } } else if (rec) { stop(); } else if (!btn.disabled) { start(); }
      });
      on(cancelBtn, 'click', function () { if (ears) { ears.cancel(); } else { cancel(); } });
      on(retryBtn, 'click', function () {
        if (job && job.up && job.up.state === 'ready') { transcribe(job); } else { leaveReview(); }
      });
      // Escape anywhere in the composer discards a recording (before the
      // box's own Escape, which clears the text).
      form.addEventListener('keydown', function (e) {
        if (!(rec || ears) || !(e.key === 'Escape' || e.key === 'Esc' || e.keyCode === 27)) { return; }
        e.preventDefault();
        e.stopPropagation();
        if (ears) { ears.cancel(); } else { cancel(); }
      }, true);
      return {
        // edited: the person changed the text, so it is checked.
        edited: function () { if (ears) { ears.touched(); } if (state === 'review') { job = null; setState('idle'); } },
        removed: function (up) { if (job && job.up === up) { job = null; if (state !== 'recording') { setState('idle'); } } },
        // sent: the answer to a spoken message may be read aloud (0272).
        sent: function () {
          if (spoken && attr(form, 'data-voice-replies') === 'on') { reader.expect(!!formThread); }
          spoken = false;
          if (state === 'review' || state === 'error') { leaveReview(); }
        },
        waiting: function () { if (state === 'uploading' || state === 'transcribing') { setStatus(''); } }
      };
    }

    function submit() {
      if (sending || voiceBusy) { return; }
      var body = ta.value.replace(/\s+$/, '');
      var ids = [];
      for (var i = 0; i < uploads.length; i++) {
        if (uploads[i].state === 'failed') { showError('Remove the files that did not upload, then send again.'); return; }
        if (uploads[i].state === 'ready') { ids.push(uploads[i].id); }
      }
      if (pending()) {
        wantSend = true;
        text(sendBtn.lastChild, transcribing > 0 ? 'Transcribing…' : 'Uploading…');
        if (voiceCtl) { voiceCtl.waiting(); }
        return;
      }
      wantSend = false;
      text(sendBtn.lastChild, 'Send');
      if (!body.replace(/^\s+/, '') && ids.length === 0) { return; }
      sending = true;
      sendBtn.disabled = true;
      form.className += ' is-sending';
      var payload = { body: body, attachments: ids };
      if (formThread) { payload.thread_id = formThread; }
      api('POST', '/api/v1/rooms/' + enc(formRoom) + '/messages', payload, function (err, data) {
        sending = false;
        sendBtn.disabled = false;
        form.className = form.className.replace(/\s*is-sending/g, '');
        if (err) { showError('The message was not sent. ' + err.message); return; }
        showError('');
        // Keep anything typed while the message was on its way.
        if (ta.value.replace(/\s+$/, '') === body) {
          ta.value = '';
        }
        if (draft) { draftSet(draft, ta.value); }
        grow();
        each(uploads, function (u) { remove(u.el); });
        uploads = [];
        refreshFiles();
        if (voiceCtl) { voiceCtl.sent(); }
        var msg = data && data.message;
        if (msg && formRoom === room) {
          var list = formThread ? threadList : mainList;
          if (!formThread && gapped()) { toLatest(); return; }
          appendMessage(msg.id, msg.seq, !!formThread);
          toBottom(list);
          markRead(msg.seq);
        }
      });
    }

    on(form, 'submit', function (e) {
      if (!hasFetch) { return; } // a normal form post
      e.preventDefault();
      submit();
    });
  }
  each($$('[data-composer]'), setupComposer);

  // A room opens ready to type (0161): its message box (the thread's reply
  // box when a thread page opens) takes the focus, the cursor after any
  // draft. Only with a mouse or trackpad: on a phone, focus would raise the
  // keyboard over the room. Nothing else focused keeps its focus.
  (function focusComposer() {
    if (pageKind !== 'chat') { return; }
    var fine = false;
    try { fine = window.matchMedia('(hover: hover) and (pointer: fine)').matches; } catch (e) {}
    if (!fine) { return; }
    var ae = d.activeElement;
    if (ae && ae !== d.body && ae !== d.documentElement) { return; }
    var ta = $('#thread-input') || $('#composer-input');
    if (!ta || ta.disabled) { return; }
    try { ta.focus({ preventScroll: true }); } catch (e) { ta.focus(); }
    var n = ta.value.length;
    try { ta.setSelectionRange(n, n); } catch (e) {}
  })();

  // ── sidebar counts ─────────────────────────────────────────────────────
  function roomLink(id) { return $('.room-list a[data-room-id="' + id + '"]'); }

  function renderCount(link) {
    var unread = parseInt(attr(link, 'data-unread'), 10) || 0;
    var mentions = parseInt(attr(link, 'data-mentions'), 10) || 0;
    remove($('.count', link));
    if (!unread && !mentions) { link.className = link.className.replace(/\s*is-unread/g, ''); return; }
    if (!/is-unread/.test(link.className)) { link.className += ' is-unread'; }
    var span = d.createElement('span');
    var sr = d.createElement('span');
    sr.className = 'sr-only';
    if (mentions) {
      span.className = 'count count-mention';
      span.appendChild(d.createTextNode('@' + mentions));
      sr.textContent = ' mentions';
    } else {
      span.className = 'count';
      span.appendChild(d.createTextNode(String(unread)));
      sr.textContent = ' unread';
    }
    span.appendChild(sr);
    link.appendChild(span);
  }

  function bump(id, field) {
    var link = roomLink(id);
    if (!link) { refreshSidebar(); return; }
    if (attr(link, 'aria-current') === 'page') { return; }
    link.setAttribute(field, String((parseInt(attr(link, field), 10) || 0) + 1));
    renderCount(link);
    menuDot();
  }

  var sidebarTimer = null;
  function refreshSidebar() {
    if (sidebarTimer) { return; }
    sidebarTimer = window.setTimeout(function () {
      sidebarTimer = null;
      var wrap = $('#room-list-wrap');
      if (!wrap) { return; }
      getHTML('/sidebar?room=' + enc(room), function (html) {
        if (!html) { return; }
        var tmp = d.createElement('div');
        tmp.innerHTML = html;
        var fresh = $('#room-list-wrap', tmp);
        var cur = $('#room-list-wrap');
        if (fresh && cur) { cur.parentNode.replaceChild(fresh, cur); }
        jumpRefresh();
      });
    }, 300);
  }

  // ── agents activity (0038) ─────────────────────────────────────────────
  // The server renders the list; on an agent.run event (debounced) and every
  // 30 seconds the page is fetched again and #agent-activity swapped in. An
  // open Cancel confirmation is left alone until it closes.
  var activityTimer = null;
  function refreshActivity(delay) {
    if (activityTimer || !$('#agent-activity')) { return; }
    activityTimer = window.setTimeout(function () {
      activityTimer = null;
      var cur = $('#agent-activity');
      if (!cur) { return; }
      if ($('details[open]', cur)) { refreshActivity(5000); return; }
      getHTML('/agents/activity', function (html) {
        if (!html) { return; }
        var doc;
        if (typeof window.DOMParser === 'function') {
          doc = new window.DOMParser().parseFromString(html, 'text/html');
        } else {
          doc = d.createElement('div');
          doc.innerHTML = html;
        }
        var fresh = $('#agent-activity', doc);
        var now = $('#agent-activity');
        if (fresh && now && !$('details[open]', now)) { now.parentNode.replaceChild(d.importNode ? d.importNode(fresh, true) : fresh, now); }
      });
    }, delay);
  }
  if (pageKind === 'agent-activity') {
    window.setInterval(function () { if (!d.hidden) { refreshActivity(0); } }, 30000);
  }

  // ── agents list or grid (0039) ─────────────────────────────────────────
  // The toggle is a pair of links (/agents?view=grid saves the pref without
  // script); with fetch, the view switches in place and the pref is saved
  // in the background.
  var agentsViews = $('[data-agents-views]');
  function applyAgentsView(v) {
    if (!agentsViews || (v !== 'list' && v !== 'grid')) { return; }
    agentsViews.setAttribute('data-view', v);
    each($$('[data-agents-view]'), function (a) {
      if (attr(a, 'data-agents-view') === v) { a.setAttribute('aria-current', 'true'); } else { a.removeAttribute('aria-current'); }
    });
  }
  if (agentsViews && hasFetch) {
    each($$('[data-agents-view]'), function (a) {
      on(a, 'click', function (e) {
        var v = attr(a, 'data-agents-view');
        e.preventDefault();
        if (attr(agentsViews, 'data-view') === v) { return; }
        applyAgentsView(v);
        api('PATCH', '/api/v1/me/prefs', { agents_view: v }, function () {});
      });
    });
  }

  // ── tasks ──────────────────────────────────────────────────────────────
  function updateTask(t) {
    each($$('[data-task-id="' + t.id + '"]'), function (el) {
      var pill = $('.pill', el);
      if (pill) { pill.className = 'pill pill-' + t.status; text(pill, t.status); }
      if (matches(el, '.task-row')) {
        var closed = t.status === 'done' || t.status === 'cancelled';
        el.className = 'task-row' + (closed ? ' is-closed' : '');
        if (t.status !== 'open') {
          // The claim button no longer applies; the server shows the status
          // form on the next load.
          var claim = $('.task-row-side form[action$="/claim"]', el);
          remove(claim);
        }
        var sel = $('select[name="status"]', el);
        if (sel) { sel.value = t.status; }
        // The status note of whoever works it (0023).
        var note = $('[data-task-note]', el);
        if (note && typeof t.status_note === 'string') {
          note.textContent = '';
          if (t.status_note) {
            var label = d.createElement('span');
            label.className = 'task-note-label';
            label.textContent = 'Status:';
            note.appendChild(label);
            note.appendChild(d.createTextNode(' ' + t.status_note));
          }
          note.hidden = !t.status_note;
        }
      } else if (t.status !== 'open') {
        remove($('.task-card-actions', el));
      }
    });
  }

  // A task board (a room's Tasks tab or a team page) lists one team's tasks,
  // from any of its rooms. A task moved to another team leaves it; a task
  // that arrives (moved here, or new) reloads it, unless a form on the page
  // is being filled in.
  var board = $('[data-task-board]');
  function boardTask(t) {
    if (!board || !t || !t.id) { return; }
    var rows = $$('.task-row[data-task-id="' + t.id + '"]');
    if (t.team_id !== attr(board, 'data-task-board')) {
      each(rows, remove);
      return;
    }
    if (rows.length) {
      updateTask(t);
      filterTasks(); // its status may have left the status filter
      return;
    }
    var a = d.activeElement;
    var busy = (a && a.form) || $$('details.confirm[open]').length > 0;
    var title = $('#task-title');
    if (!busy && !(title && title.value)) { window.location.reload(); }
  }

  // ── task filter (0044) ─────────────────────────────────────────────────
  // The board's title and number filter is a GET form (?q=); this filters
  // the rows as you type, with the rules of store.TaskQuery (keep the two
  // in step): every word must match; a word matches a substring of the
  // title (the server renders it lower-cased with punctuation dropped, in
  // data-task-words), a number matches the issue a title names
  // (data-task-issues) or a title word that is that number, and 4+
  // characters (6+ if all digits) that begin the task's id find it. Every
  // task is in the page, hidden when the filters leave it out.
  var taskForm = $('[data-task-filter-form]');
  var taskQ = $('[data-task-filter]');
  // Runs of anything that is not a letter or digit (ASCII punctuation,
  // Latin-1 symbols, general and CJK punctuation).
  var taskSep = /[\s!-\/:-@\[-`{-~\u00a0-\u00bf\u00d7\u00f7\u2000-\u206f\u2190-\u2bff\u2e00-\u2e7f\u3000-\u303f\uff01-\uff0f]+/;
  function splitWords(s, re) {
    var out = [];
    each(s.toLowerCase().split(re), function (w) { if (w) { out.push(w); } });
    return out;
  }
  function isDigits(s) { return /^[0-9]+$/.test(s); }
  function taskMatches(row, words) {
    var id = attr(row, 'data-task-id').toLowerCase();
    var norm = attr(row, 'data-task-words');
    var tokens = ' ' + norm + ' ';
    var issues = ' ' + attr(row, 'data-task-issues') + ' ';
    for (var i = 0; i < words.length; i++) {
      var w = words[i].replace(/^#+/, '');
      if (w.length >= 4 && id.indexOf(w) === 0 && (!isDigits(w) || w.length >= 6)) { continue; }
      var parts = splitWords(words[i], taskSep);
      for (var j = 0; j < parts.length; j++) {
        var p = parts[j];
        if (isDigits(p)) {
          if (tokens.indexOf(' ' + p + ' ') < 0 && issues.indexOf(' ' + parseInt(p, 10) + ' ') < 0) { return false; }
        } else if (norm.indexOf(p) < 0) {
          return false;
        }
      }
    }
    return true;
  }
  function boardHref(status, q) {
    var qs = [];
    if (status) { qs.push('status=' + enc(status)); }
    if (q) { qs.push('q=' + enc(q).replace(/%20/g, '+')); }
    return attr(taskForm, 'action') + (qs.length ? '?' + qs.join('&') : '');
  }
  function filterTasks() {
    if (!taskForm || !taskQ) { return; }
    var q = taskQ.value.replace(/^\s+|\s+$/g, '');
    var words = splitWords(q, /\s+/);
    var sel = $('input[name="status"]', taskForm);
    sel = sel ? sel.value : '';
    var counts = {};
    var all = 0;
    var shown = 0;
    each($$('[data-task-list] > .task-row'), function (row) {
      var st = $('.task-row-status .pill', row);
      st = st ? st.textContent : '';
      var ok = taskMatches(row, words);
      if (ok) { counts[st] = (counts[st] || 0) + 1; all++; }
      row.hidden = !ok || (sel !== '' && st !== sel);
      if (!row.hidden) { shown++; }
    });
    each($$('[data-filter-status]'), function (a) {
      var s = attr(a, 'data-filter-status');
      var n = s ? (counts[s] || 0) : all;
      var c = $('.count', a);
      if (c) { text(c, String(n)); c.hidden = !n; }
      a.setAttribute('href', boardHref(s, q));
    });
    each($$('[data-task-list] input[name="next"]'), function (inp) { inp.value = boardHref(sel, q); });
    each($$('[data-task-filter-clear]'), function (a) { a.setAttribute('href', boardHref(sel, '')); });
    var x = $('.task-find-box [data-task-filter-clear]');
    if (x) { x.hidden = !q; }
    var list = $('[data-task-list]');
    if (list) { list.hidden = !shown; }
    var empty = $('[data-task-empty]');
    if (empty) { empty.hidden = shown > 0; }
    var plain = $('[data-task-empty-plain]');
    if (plain) { plain.hidden = !!q || !plain.textContent; }
    each($$('[data-task-nomatch]'), function (el) { el.hidden = !q; });
    text($('[data-task-nomatch-q]'), q);
    text($('[data-task-filter-count]'), q ? plural(shown, 'task', 'tasks') + ' shown' : '');
    if (window.history && window.history.replaceState) {
      try { window.history.replaceState(window.history.state, '', boardHref(sel, q) + window.location.hash); } catch (err) { /* ignore */ }
    }
  }
  if (taskForm && taskQ) {
    remove($('[data-task-filter-submit]', taskForm));
    on(taskQ, 'input', filterTasks);
    on(taskQ, 'search', filterTasks); // the field's own clear button
    on(taskQ, 'keydown', function (e) {
      if (!(e.key === 'Escape' || e.key === 'Esc' || e.keyCode === 27) || !taskQ.value) { return; }
      e.preventDefault();
      e.stopPropagation();
      taskQ.value = '';
      filterTasks();
    });
    on(taskForm, 'submit', function (e) { e.preventDefault(); filterTasks(); });
    each($$('[data-task-filter-clear]'), function (a) {
      on(a, 'click', function (e) {
        e.preventDefault();
        taskQ.value = '';
        filterTasks();
        taskQ.focus();
      });
    });
  }

  // The documentation index's filter (/docs?q=) as you type, with the
  // server's rule (internal/web/docs.go, keep the two in step): a page is
  // shown when its words include every word of the query, and its sections
  // when the page's title or summary matches, or the section's own title.
  var docsForm = $('[data-docs-filter-form]');
  var docsQ = $('[data-docs-filter]');
  function hasAll(s, words) {
    for (var i = 0; i < words.length; i++) { if (s.indexOf(words[i]) < 0) { return false; } }
    return true;
  }
  function filterDocs() {
    var q = docsQ.value.replace(/^\s+|\s+$/g, '');
    var words = splitWords(q, /\s+/);
    var shown = 0;
    each($$('[data-docs-row]'), function (row) {
      row.hidden = !hasAll(attr(row, 'data-docs-words'), words);
      if (!row.hidden) { shown++; }
      var pageHit = hasAll(attr(row, 'data-docs-page'), words);
      each($$('[data-docs-section]', row), function (li) {
        li.hidden = !pageHit && !hasAll(attr(li, 'data-docs-section'), words);
      });
    });
    var none = $('[data-docs-none]');
    if (none) { none.hidden = shown > 0; }
    text($('[data-docs-none-q]'), q);
    text($('[data-docs-filter-count]'), q ? plural(shown, 'page', 'pages') + ' shown' : '');
    if (window.history && window.history.replaceState) {
      try { window.history.replaceState(window.history.state, '', '/docs' + (q ? '?q=' + enc(q).replace(/%20/g, '+') : '')); } catch (err) { /* ignore */ }
    }
  }
  if (docsForm && docsQ) {
    remove($('[data-docs-filter-submit]', docsForm));
    on(docsQ, 'input', filterDocs);
    on(docsQ, 'search', filterDocs);
    on(docsForm, 'submit', function (e) { e.preventDefault(); filterDocs(); });
  }

  // ── system status entries (0101) ───────────────────────────────────────
  // Live working/queued rows and settled stopped/failed system status lines
  // (separate from messages; no author). Loaded from /status on page load
  // and reconnect, and updated in place by "status" WebSocket events.
  var mainWork = $('[data-agent-work]');
  var threadWork = $('[data-agent-work-thread]');
  var statusEntries = {};
  var statusOrder = [];
  var expandedStatus = {};
  var stoppingRuns = {};
  var stopErrors = {};
  // Dismissed status entries (0159) are kept in localStorage, so a
  // dismissed failure stays dismissed through reloads and reconnects; only
  // an entry that becomes active again shows once more. Kept for 2 days
  // (the server keeps settled entries for 1).
  var dismissKey = 'agora.dismissedStatus';
  function dismissStore() { try { return window.localStorage || null; } catch (e) { return null; } }
  var dismissedStatus = (function () {
    var st = dismissStore(), out = {}, now = Date.now();
    if (!st) { return out; }
    try {
      var saved = JSON.parse(st.getItem(dismissKey) || '{}');
      for (var k in saved) {
        if (Object.prototype.hasOwnProperty.call(saved, k) && typeof saved[k] === 'number' && now - saved[k] < 2 * 86400000) { out[k] = saved[k]; }
      }
    } catch (e) {}
    return out;
  })();
  function saveDismissed() {
    var st = dismissStore();
    if (!st) { return; }
    try { st.setItem(dismissKey, JSON.stringify(dismissedStatus)); } catch (e) {}
  }
  // supersededStatus: a settled entry is hidden once the same agent has a
  // later entry in the same room or thread: its failure is history.
  function supersededStatus(entry) {
    if (!entry || entry.state === 'running' || entry.state === 'queued') { return false; }
    var who = entry.subject && entry.subject.id;
    if (!who) { return false; }
    var later = false;
    each(statusOrder, function (k) {
      var o = statusEntries[k];
      if (!o || o.id === entry.id || !o.subject || o.subject.id !== who) { return; }
      if ((o.thread_id || '') !== (entry.thread_id || '')) { return; }
      if ((o.created_at || '') > (entry.created_at || '')) { later = true; }
    });
    return later;
  }
  var statusTick = null;

  function formatElapsed(ms) {
    if (isNaN(ms) || ms < 0) { ms = 0; }
    var secs = Math.floor(ms / 1000);
    if (secs < 60) { return secs + 's'; }
    var mins = Math.floor(secs / 60);
    var rem = secs % 60;
    if (mins < 60) { return mins + 'm ' + (rem < 10 ? '0' : '') + rem + 's'; }
    var hrs = Math.floor(mins / 60);
    var rmin = mins % 60;
    return hrs + 'h ' + rmin + 'm';
  }

  function statusStartMs(entry) {
    var iso = (entry.state === 'running' && entry.started_at) ? entry.started_at : entry.created_at;
    var t = iso ? Date.parse(iso) : NaN;
    return isNaN(t) ? Date.now() : t;
  }

  function updateElapsedNodes() {
    var now = Date.now();
    each($$('[data-status-elapsed]'), function (el) {
      var start = parseInt(attr(el, 'data-status-elapsed'), 10);
      if (isNaN(start)) { return; }
      el.textContent = formatElapsed(now - start);
    });
  }

  function syncStatusTimer() {
    var anyActive = false;
    each(statusOrder, function (id) {
      var e = statusEntries[id];
      if (e && (e.state === 'running' || e.state === 'queued')) { anyActive = true; }
    });
    if (anyActive && !statusTick) {
      statusTick = window.setInterval(updateElapsedNodes, 1000);
    } else if (!anyActive && statusTick) {
      window.clearInterval(statusTick);
      statusTick = null;
    }
  }

  function waitPhrase(w) {
    switch (w) {
      case 'no_runner': return ': no runner online';
      case 'agent_busy': return ': agent busy';
      case 'no_slot': return ': waiting for a runner slot';
      case 'disabled': return ': agent disabled';
      default: return '';
    }
  }

  function stopRun(runID, btn) {
    if (!runID || stoppingRuns[runID]) { return; }
    stoppingRuns[runID] = true;
    delete stopErrors[runID];
    if (btn) {
      btn.disabled = true;
      btn.textContent = 'Stopping\u2026';
    }
    api('POST', '/api/v1/runs/' + enc(runID) + '/cancel', {}, function (err, data, status) {
      delete stoppingRuns[runID];
      if (err && status !== 409) {
        stopErrors[runID] = err.message || 'Could not stop this run.';
        renderStatus();
        return;
      }
      delete stopErrors[runID];
      loadRoomStatus();
    });
  }

  function statusRow(entry, inMain) {
    var sub = entry.subject || {};
    var state = entry.state || 'running';
    var active = state === 'running' || state === 'queued';
    var row = d.createElement('div');
    row.className = 'status-entry is-' + state;
    row.setAttribute('data-status-entry', entry.id);
    row.setAttribute('data-status-state', state);
    if (entry.run_id) { row.setAttribute('data-run-id', entry.run_id); }
    row.setAttribute('role', 'status');

    var head = d.createElement('div');
    head.className = 'status-head';

    var dot = d.createElement('span');
    dot.className = 'status-dot';
    dot.setAttribute('aria-hidden', 'true');
    head.appendChild(dot);

    if (sub.id || sub.handle) {
      var av = d.createElement('span');
      av.className = 'avatar avatar-xs avatar-agent';
      av.setAttribute('aria-hidden', 'true');
      if (sub.avatar && /^\/[^\/]/.test(sub.avatar)) {
        var img = d.createElement('img');
        img.alt = '';
        img.src = sub.avatar;
        av.appendChild(img);
      } else {
        var icon = $('[data-icon-agent] svg');
        if (icon) { av.innerHTML = icon.outerHTML; }
      }
      head.appendChild(av);
    }

    var body = d.createElement('div');
    body.className = 'status-text';

    var who = d.createElement('span');
    who.className = 'status-subject';
    who.textContent = sub.handle ? ('@' + sub.handle) : (sub.name || 'Agent');
    body.appendChild(who);

    var phrase = '';
    if (state === 'running') {
      phrase = ' is working';
      if (entry.reason === 'routed') { phrase += ' (picked by the router)'; }
      if (entry.reason === 'check') { phrase += ' (checking tasks)'; }
      if (entry.reason === 'schedule') { phrase += entry.schedule ? ' (scheduled: ' + entry.schedule + ')' : ' (scheduled)'; }
    } else if (state === 'queued') {
      phrase = ' is queued' + waitPhrase(entry.wait_reason);
      if (entry.reason === 'routed') { phrase += ' (picked by the router)'; }
      if (entry.reason === 'schedule') { phrase += entry.schedule ? ' (scheduled: ' + entry.schedule + ')' : ' (scheduled)'; }
    } else if (state === 'stopped') {
      var actorName = entry.actor ? (entry.actor.name || (entry.actor.handle ? '@' + entry.actor.handle : '')) : '';
      phrase = actorName ? (' was stopped by ' + actorName) : ' was stopped';
    } else if (state === 'failed') {
      phrase = ' failed' + (entry.summary ? ': ' + entry.summary : '');
    }
    body.appendChild(d.createTextNode(phrase));

    if (inMain && entry.thread_id && entry.thread_id !== threadID) {
      body.appendChild(d.createTextNode(' in '));
      var link = d.createElement('a');
      link.href = '/r/' + enc(room) + '/t/' + enc(entry.thread_id);
      link.textContent = 'a thread';
      body.appendChild(link);
    }

    if (active) {
      var startMs = statusStartMs(entry);
      var sep1 = d.createElement('span');
      sep1.className = 'status-sep';
      sep1.textContent = ' \u00b7 ';
      body.appendChild(sep1);
      var elEl = d.createElement('span');
      elEl.className = 'status-elapsed';
      elEl.setAttribute('data-status-elapsed', String(startMs));
      elEl.textContent = formatElapsed(Date.now() - startMs);
      body.appendChild(elEl);
    }

    if (entry.can_see_steps && entry.current_step && state === 'running') {
      var sep2 = d.createElement('span');
      sep2.className = 'status-sep';
      sep2.textContent = ' \u00b7 ';
      body.appendChild(sep2);
      var cur = d.createElement('span');
      cur.className = 'status-step';
      cur.setAttribute('data-status-current-step', '');
      cur.textContent = entry.current_step;
      body.appendChild(cur);
    }

    head.appendChild(body);

    var actions = d.createElement('div');
    actions.className = 'status-actions';
    var steps = (entry.can_see_steps && entry.steps) ? entry.steps : [];
    var isOpen = !!expandedStatus[entry.id];

    if (steps.length > 0) {
      var toggle = d.createElement('button');
      toggle.type = 'button';
      toggle.className = 'status-toggle';
      toggle.setAttribute('data-status-toggle', entry.id);
      toggle.setAttribute('aria-expanded', isOpen ? 'true' : 'false');
      toggle.textContent = isOpen ? 'Hide steps' : plural(steps.length, 'step', 'steps');
      on(toggle, 'click', function () {
        expandedStatus[entry.id] = !expandedStatus[entry.id];
        renderStatus();
      });
      actions.appendChild(toggle);
    }

    // Watch (0182): the run's terminal in Belfry's web UI. The server sends
    // watch_url only to the agent's owner while the run is running. Always a
    // new tab, never embedded.
    if (state === 'running' && entry.watch_url && /^https?:\/\//i.test(entry.watch_url)) {
      var watch = d.createElement('a');
      watch.className = 'btn btn-sm status-watch';
      watch.href = entry.watch_url;
      watch.target = '_blank';
      watch.rel = 'noopener noreferrer';
      watch.setAttribute('data-status-watch', entry.run_id || entry.id);
      watch.setAttribute('aria-label', 'Watch ' + (sub.handle ? '@' + sub.handle : (sub.name || 'agent')) + ' work (opens in a new tab)');
      watch.textContent = 'Watch';
      actions.appendChild(watch);
    }

    if (active && entry.can_stop && entry.run_id) {
      var stopBtn = d.createElement('button');
      stopBtn.type = 'button';
      stopBtn.className = 'btn btn-sm status-stop';
      stopBtn.setAttribute('data-status-stop', entry.run_id);
      stopBtn.setAttribute('aria-label', 'Stop ' + (sub.handle ? '@' + sub.handle : (sub.name || 'agent')));
      if (stoppingRuns[entry.run_id]) {
        stopBtn.disabled = true;
        stopBtn.textContent = 'Stopping\u2026';
      } else {
        stopBtn.textContent = 'Stop';
      }
      on(stopBtn, 'click', function () { stopRun(entry.run_id, stopBtn); });
      actions.appendChild(stopBtn);
    }

    if (!active) {
      var dismiss = d.createElement('button');
      dismiss.type = 'button';
      dismiss.className = 'status-dismiss';
      dismiss.setAttribute('aria-label', 'Dismiss status');
      dismiss.textContent = '\u00d7';
      on(dismiss, 'click', function () {
        dismissedStatus[entry.id] = Date.now();
        saveDismissed();
        renderStatus();
      });
      actions.appendChild(dismiss);
    }

    if (actions.childNodes.length > 0) { head.appendChild(actions); }
    row.appendChild(head);

    if (entry.run_id && stopErrors[entry.run_id]) {
      var errEl = d.createElement('p');
      errEl.className = 'status-error';
      errEl.setAttribute('role', 'alert');
      errEl.textContent = stopErrors[entry.run_id];
      row.appendChild(errEl);
    }

    if (isOpen && steps.length > 0) {
      var ol = d.createElement('ol');
      ol.className = 'status-steps';
      ol.setAttribute('data-status-steps', entry.id);
      var baseMs = statusStartMs(entry);
      each(steps, function (st) {
        var li = d.createElement('li');
        li.className = 'status-step-item';
        var txt = d.createElement('span');
        txt.className = 'status-step-item-text';
        txt.textContent = st.text || '';
        li.appendChild(txt);
        if (st.at) {
          var atMs = Date.parse(st.at);
          if (!isNaN(atMs)) {
            var tm = d.createElement('span');
            tm.className = 'status-step-item-time';
            tm.textContent = '+' + formatElapsed(Math.max(0, atMs - baseMs));
            li.appendChild(tm);
          }
        }
        ol.appendChild(li);
      });
      row.appendChild(ol);
    }

    return row;
  }

  function renderStatus() {
    each([[mainWork, true], [threadWork, false]], function (spec) {
      var box = spec[0];
      if (!box) { return; }
      var list = spec[1] ? mainList : threadList;
      var wasBottom = atBottom(list);
      box.innerHTML = '';
      var n = 0;
      each(statusOrder, function (id) {
        var entry = statusEntries[id];
        if (!entry || dismissedStatus[id] || supersededStatus(entry)) { return; }
        if (spec[1]) {
          // The room shows every entry except those shown in the open thread panel.
          if (entry.thread_id && entry.thread_id === threadID && threadWork) { return; }
        } else if (!entry.thread_id || entry.thread_id !== threadID) {
          return;
        }
        box.appendChild(statusRow(entry, spec[1]));
        n++;
      });
      box.hidden = n === 0;
      if (wasBottom) { toBottom(list); }
    });
    syncStatusTimer();
  }

  function statusEvent(data) {
    if (!data) { return; }
    if (data.action === 'remove') {
      var id = data.id;
      if (!id && data.run_id) {
        each(statusOrder, function (k) {
          if (statusEntries[k] && statusEntries[k].run_id === data.run_id) { id = k; }
        });
      }
      if (id && statusEntries[id]) {
        delete statusEntries[id];
        delete expandedStatus[id];
        var idx = statusOrder.indexOf(id);
        if (idx !== -1) { statusOrder.splice(idx, 1); }
        renderStatus();
      }
      return;
    }
    if (data.action === 'upsert' && data.entry && data.entry.id) {
      var e = data.entry;
      if (dismissedStatus[e.id] && (e.state === 'running' || e.state === 'queued')) {
        delete dismissedStatus[e.id];
        saveDismissed();
      }
      if (e.run_id && e.state !== 'running' && e.state !== 'queued') { delete stopErrors[e.run_id]; }
      statusEntries[e.id] = e;
      if (statusOrder.indexOf(e.id) === -1) { statusOrder.push(e.id); }
      renderStatus();
    }
  }

  // loadRoomStatus loads active and recently settled system status entries
  // when the room opens or the live stream reconnects.
  var statusLoading = false;
  function loadRoomStatus() {
    if (!roomID || pageKind !== 'chat' || !hasFetch || statusLoading || (!mainWork && !threadWork)) { return; }
    statusLoading = true;
    api('GET', '/api/v1/rooms/' + enc(roomID) + '/status', null, function (err, data) {
      statusLoading = false;
      if (err || !data || !data.entries) { return; }
      var nextMap = {};
      var nextOrder = [];
      each(data.entries, function (e) {
        if (!e || !e.id) { return; }
        nextMap[e.id] = e;
        nextOrder.push(e.id);
      });
      statusEntries = nextMap;
      statusOrder = nextOrder;
      renderStatus();
    });
  }
  loadRoomStatus();

  // memberChanged swaps a member's avatar in messages already on the page.
  function memberChanged(m) {
    // A new name (0046): a post through a key shows the first name only.
    if (m.name) {
      each($$('li.msg[data-author="' + m.id + '"] .msg-author'), function (el) {
        var head = el.parentNode;
        var viaKey = head && $('.via', head) && !$('.via', head).textContent.match(/^\s*agent\s*$/);
        text(el, viaKey ? m.name.split(/\s+/)[0] : m.name);
      });
    }
    each($$('li.msg[data-author="' + m.id + '"] > .avatar'), function (av) {
      if (m.avatar && /^\/[^\/]/.test(m.avatar)) {
        var img = $('img', av);
        if (!img) {
          img = d.createElement('img');
          img.alt = '';
          av.innerHTML = '';
          av.appendChild(img);
        }
        img.src = m.avatar;
      }
    });
  }

  // ── stale tab after a deploy (0080) ────────────────────────────────────
  // The page says which build rendered it (<meta name="agora-build">); the
  // live stream's hello says which build is serving now. A deploy restarts
  // the server, the stream reconnects, and a different build means this
  // tab runs old code. Hidden or idle: reload. Busy (text being typed,
  // unsaved changes, files attached): show a bar, and reload the next time
  // the tab comes back idle. Never under someone typing. Other tabs learn
  // the new build through localStorage; tabs without a stream ask /healthz
  // at most once an hour when they become visible.
  var BUILD_KEY = 'agora.build.seen';
  var BUILD_CHECKED_KEY = 'agora.build.checked';
  var BUILD_TRIED_KEY = 'agora.build.reloaded';
  var buildLoadedAt = Date.now();
  var staleBuild = null;
  var buildReloading = false;
  function runningBuild() {
    var m = $('meta[name="agora-build"]');
    var v = m ? attr(m, 'content') : '';
    return v && v !== 'dev' ? v : '';
  }
  function keep(area, k, v) { try { window[area].setItem(k, v); } catch (e) {} }
  function recall(area, k) { try { return window[area].getItem(k); } catch (e) { return null; } }
  function unsaved() {
    // Focus alone isn't busy (a room focuses its composer on load); a
    // focused field with text in it is.
    var a = d.activeElement;
    if (a && a.isContentEditable && a.textContent) { return true; }
    if (a && (a.tagName === 'TEXTAREA' || (a.tagName === 'INPUT' && !/^(button|submit|reset|checkbox|radio|file|hidden|image|range|color)$/.test(a.type))) && a.value) { return true; }
    var files = $('[data-files]');
    if (files && !files.hidden && files.children.length) { return true; }
    var els = $$('textarea, input, select');
    for (var i = 0; i < els.length; i++) {
      var el = els[i];
      if (el.type === 'hidden' || el.type === 'submit' || el.type === 'button') { continue; }
      if (el.type === 'file') { if (el.files && el.files.length) { return true; } continue; }
      if (el.type === 'checkbox' || el.type === 'radio') { if (el.checked !== el.defaultChecked) { return true; } continue; }
      if (el.tagName === 'SELECT') {
        for (var j = 0; j < el.options.length; j++) { if (el.options[j].selected !== el.options[j].defaultSelected) { return true; } }
        continue;
      }
      if (el.value !== el.defaultValue) { return true; }
    }
    return false;
  }
  function reloadForBuild() {
    if (buildReloading) { return; }
    // Once per build per tab: if the page still says the old build after a
    // reload (a cache in the way), show the bar rather than loop.
    if (recall('sessionStorage', BUILD_TRIED_KEY) === staleBuild) { showBuildBar(); return; }
    keep('sessionStorage', BUILD_TRIED_KEY, staleBuild);
    buildReloading = true;
    window.location.reload();
  }
  function showBuildBar() {
    if ($('#update-bar')) { return; }
    var bar = d.createElement('div');
    bar.id = 'update-bar';
    bar.className = 'update-bar';
    bar.setAttribute('role', 'status');
    var msg = d.createElement('span');
    msg.textContent = 'Agora was updated.';
    var btn = d.createElement('button');
    btn.type = 'button';
    btn.className = 'btn btn-sm';
    btn.textContent = 'Reload';
    on(btn, 'click', function () {
      keep('sessionStorage', BUILD_TRIED_KEY, '');
      buildReloading = true;
      window.location.reload();
    });
    bar.appendChild(msg);
    bar.appendChild(btn);
    d.body.appendChild(bar);
  }
  function actOnStale() {
    if (!staleBuild) { return; }
    if (d.hidden || !unsaved()) { reloadForBuild(); } else { showBuildBar(); }
  }
  // noticeBuild takes a build the server reported (fromServer) or another
  // tab saw.
  function noticeBuild(build, fromServer) {
    var running = runningBuild();
    if (!running || !build || build === 'dev') { return; }
    if (fromServer) { keep('localStorage', BUILD_KEY, JSON.stringify({ build: build, at: Date.now() })); }
    if (build === running) { return; }
    staleBuild = build;
    actOnStale();
  }
  function checkBuild() {
    if (!runningBuild() || typeof window.fetch !== 'function') { return; }
    var last = parseInt(recall('localStorage', BUILD_CHECKED_KEY), 10) || 0;
    var now = Date.now();
    if (last && last <= now && now - last < 3600000) { return; }
    keep('localStorage', BUILD_CHECKED_KEY, String(now));
    window.fetch('/healthz', { cache: 'no-store', credentials: 'same-origin' }).then(function (r) {
      return r.ok ? r.text() : '';
    }).then(function (t) {
      var m = /^ok (\S+)/.exec(t || '');
      if (m) { noticeBuild(m[1], true); }
    }, function () {});
  }
  function seenElsewhere() {
    var seen = null;
    try { seen = JSON.parse(recall('localStorage', BUILD_KEY) || 'null'); } catch (err) {}
    if (seen && seen.at > buildLoadedAt) { noticeBuild(seen.build, false); }
  }
  on(window, 'storage', function (e) {
    if (e.key === BUILD_KEY && e.newValue) { seenElsewhere(); }
  });
  on(d, 'visibilitychange', function () {
    if (staleBuild) { actOnStale(); return; }
    if (d.hidden) { return; }
    seenElsewhere();
    if (!staleBuild) { checkBuild(); }
  });

  // suggestMention shows, under the viewer's own message, the people
  // System 1 found it asks for (0103), each with their description and a
  // Mention button that puts @handle in the composer of the message's
  // conversation. The message may not be on the page yet: try again.
  function suggestMention(data, tries) {
    if (!data || !data.message_id || !data.people || !data.people.length) { return; }
    var el = $('#m-' + data.message_id) || $('#tm-' + data.message_id);
    if (!el) {
      if (tries < 5) { setTimeout(function () { suggestMention(data, tries + 1); }, 800); }
      return;
    }
    if (el.nextElementSibling && attr(el.nextElementSibling, 'data-suggest-for') === data.message_id) { return; }
    var box = d.createElement('li');
    box.className = 'mention-suggest';
    box.setAttribute('data-suggest-for', data.message_id);
    box.setAttribute('role', 'note');
    var lead = d.createElement('span');
    text(lead, 'Ask');
    box.appendChild(lead);
    each(data.people, function (p, i) {
      var who = d.createElement('span');
      who.className = 'mention-suggest-who';
      var h = d.createElement('strong');
      text(h, '@' + p.handle);
      who.appendChild(h);
      if (p.description) {
        var ds = d.createElement('span');
        ds.className = 'mention-suggest-desc';
        text(ds, ' · ' + p.description);
        who.appendChild(ds);
      }
      box.appendChild(who);
      var b = d.createElement('button');
      b.type = 'button';
      b.className = 'btn btn-sm';
      text(b, 'Mention');
      b.setAttribute('aria-label', 'Mention @' + p.handle);
      on(b, 'click', function () {
        var form = null;
        each($$('form[data-composer]'), function (f) {
          if ((attr(f, 'data-thread') || '') === (data.thread_id || '')) { form = form || f; }
        });
        var ta = form && $('textarea[name="body"]', form);
        if (ta) {
          var tag = '@' + p.handle + ' ';
          if (ta.value.indexOf(tag) < 0) { ta.value = tag + ta.value; }
          ta.focus();
          ta.setSelectionRange(ta.value.length, ta.value.length);
          ta.dispatchEvent(new Event('input', { bubbles: true }));
        }
        dropNode(box);
      });
      box.appendChild(b);
    });
    var note = d.createElement('span');
    note.className = 'text-faint';
    text(note, 'Suggested from their descriptions; nobody was notified.');
    box.appendChild(note);
    var x = d.createElement('button');
    x.type = 'button';
    x.className = 'btn btn-sm';
    text(x, 'Dismiss');
    on(x, 'click', function () { dropNode(box); });
    box.appendChild(x);
    el.parentNode.insertBefore(box, el.nextSibling);
  }
  function dropNode(n) { if (n && n.parentNode) { n.parentNode.removeChild(n); } }

  // ── the live stream ────────────────────────────────────────────────────
  function handle(ev) {
    var data = ev.data || {};
    var here = ev.room && ev.room === roomID;
    switch (ev.type) {
      case 'message.created':
        if (here) {
          if (!data.thread_id) {
            if (pageKind === 'chat') { appendMessage(data.id, data.seq, false); }
          } else if (data.thread_id === threadID) {
            appendMessage(data.id, data.seq, true);
          }
          if (pageKind === 'chat' && data.author && data.author.id !== meID) {
            if (d.hidden || !atBottom(mainList)) { unseen++; setTitle(); }
            markRead(data.seq);
          }
        } else if (data.author && data.author.id !== meID) {
          bump(ev.room, 'data-unread');
          if (d.hidden) { unseen++; setTitle(); }
        }
        break;
      case 'message.updated':
      case 'message.deleted':
        if (here) { refreshMessage(data.id); }
        break;
      case 'thread.updated':
        if (here) {
          refreshMessage(data.thread_id);
          if (data.thread_id === threadID) { text($('[data-reply-count]'), plural(data.reply_count, 'reply', 'replies')); }
        }
        break;
      case 'task.created':
      case 'task.updated':
        if (here) {
          updateTask(data);
          if (data.message_id) { refreshMessage(data.message_id); }
        }
        boardTask(data);
        break;
      case 'task.deleted':
        if (here) {
          each($$('.task-row[data-task-id="' + data.id + '"]'), remove);
          filterTasks();
          if (data.message_id) { refreshMessage(data.message_id); }
        }
        break;
      case 'pin.created':
      case 'pin.updated':
      case 'pin.deleted':
        if (here) {
          var pc = $('[data-pin-count]');
          if (pc && ev.type !== 'pin.updated') {
            var n = Math.max(0, (parseInt(pc.textContent, 10) || 0) + (ev.type === 'pin.created' ? 1 : -1));
            pc.firstChild.nodeValue = String(n);
            pc.hidden = n === 0;
          }
          if (data.message_id) { refreshMessage(data.message_id); }
          // The Pins tab reloads to show the change, unless a note is
          // being written or edited there.
          if (pageKind === 'pins') {
            var busy = d.activeElement && d.activeElement.tagName === 'TEXTAREA' && d.activeElement.value;
            if (!busy) { window.location.reload(); }
          }
        }
        break;
      case 'room.updated':
        var link = roomLink(ev.room);
        if (link) { text($('.room-name', link), data.name); }
        if (here) {
          text($('[data-room-name]'), data.name);
          text($('[data-room-topic]'), data.topic || 'No topic yet.');
        }
        break;
      case 'room.git':
        // The Git tab (0034) reloads to show a new snapshot.
        if (here && pageKind === 'git') { window.location.reload(); return; }
        break;
      case 'room.retired':
      case 'room.unretired':
        // Retired rooms are listed apart, and a retired room is read-only:
        // reload the room to show its banner (or its composer again).
        refreshSidebar();
        if (here) { window.location.reload(); return; }
        break;
      case 'room.deleted':
        if (here) { window.location.href = '/'; return; }
        remove(closest(roomLink(ev.room), 'li'));
        break;
      case 'member.added':
        if (data.member && data.member.id === meID) { refreshSidebar(); }
        break;
      case 'member.removed':
        if (data.member_id === meID) {
          if (here) { window.location.href = '/'; return; }
          refreshSidebar();
        }
        break;
      case 'room.created':
      case 'room.restored':
        refreshSidebar();
        break;
      case 'status':
        if (here && pageKind === 'chat') { statusEvent(data); }
        break;
      case 'agent.run':
        if (pageKind === 'agent-activity') { refreshActivity(400); }
        break;
      case 'mention.suggested':
        // System 1 found whom the viewer's message asks for (0103): offered
        // to the author only, under the message, to mention or dismiss.
        if (here) { suggestMention(data, 0); }
        break;
      case 'member.updated':
        // An avatar or name changed: the next page load shows it everywhere.
        if (here && data.member && data.member.id) { memberChanged(data.member); }
        break;
      case 'prefs.updated':
        if (data.prefs) {
          each($$('form[data-composer]'), function (f) {
            if (data.prefs.send_key) { f.setAttribute('data-send-key', data.prefs.send_key); }
            if (data.prefs.send_key_touch) { f.setAttribute('data-send-key-touch', data.prefs.send_key_touch); }
            each(['end', 'wait', 'replies'], function (k) {
              var v = data.prefs['voice_' + k];
              if (v && f.hasAttribute('data-voice-' + k)) { f.setAttribute('data-voice-' + k, v); }
            });
            if (data.prefs.voice_language && f.hasAttribute('data-voice-lang')) { f.setAttribute('data-voice-lang', data.prefs.voice_language); }
          });
          each(sendKeyWatchers, function (fn) { fn(); });
          each(voiceWatchers, function (w) { w.refresh(); });
          applyTheme(data.prefs.theme, data.prefs.appearance);
          applyAgentsView(data.prefs.agents_view);
        }
        break;
      case 'inbox.item':
        if (data.key_id) { break; }
        // Something needs this person now (0139): show it whatever page
        // or room is open.
        if (data.reason === 'attention' && data.message_id) { attentionBanner(data.message_id); }
        if (!here || d.hidden || pageKind !== 'chat') {
          if (!here) { bump(ev.room, 'data-mentions'); }
          // A hidden tab already counted the message itself above (in
          // another room, or in this room's chat).
          var counted = d.hidden && (!here || pageKind === 'chat');
          if (!counted) { unseen++; setTitle(); }
        }
        break;
      case 'feed.updated':
      case 'feed.read':
        feedEvent(ev.type, data);
        break;
      case 'notifications.cleared':
        // The person came back on another page or device.
        if (d.hidden || pageKind !== 'chat') { unseen = 0; setTitle(); }
        closeShownNotifications();
        break;
    }
  }

  // attentionBanner pins a "needs you" bar to the top of the page, linking
  // to the message (0139). One per message; Dismiss removes it.
  function attentionBanner(messageID) {
    if (d.getElementById('attn-' + messageID)) { return; }
    var bar = d.createElement('div');
    bar.className = 'attention-banner';
    bar.id = 'attn-' + messageID;
    bar.setAttribute('role', 'alert');
    var a = d.createElement('a');
    a.href = '/m/' + encodeURIComponent(messageID);
    a.textContent = 'An agent needs you: a task is blocked or waiting on your decision. Open it';
    var x = d.createElement('button');
    x.type = 'button';
    x.className = 'btn btn-sm';
    x.textContent = 'Dismiss';
    x.addEventListener('click', function () { bar.remove(); });
    bar.appendChild(a);
    bar.appendChild(x);
    d.body.insertBefore(bar, d.body.firstChild);
  }

  var statusEl = $('#live-status');
  var cursor = parseInt(attr(shell, 'data-cursor'), 10) || 0;
  var ws = null;
  var retry = 0;
  var retryTimer = null;
  var statusTimer = null;

  function showStatus(show) {
    if (!statusEl) { return; }
    if (show) {
      if (!statusTimer && statusEl.hidden) {
        // Only for an outage that lasts; a quick reconnect shows nothing.
        statusTimer = window.setTimeout(function () { statusTimer = null; statusEl.hidden = false; }, 3000);
      }
    } else {
      if (statusTimer) { window.clearTimeout(statusTimer); statusTimer = null; }
      statusEl.hidden = true;
    }
  }

  function connect() {
    if (!live || typeof window.WebSocket !== 'function' && typeof window.WebSocket !== 'object') { return; }
    if (ws) { return; }
    if (retryTimer) { window.clearTimeout(retryTimer); retryTimer = null; }
    var proto = window.location.protocol === 'https:' ? 'wss://' : 'ws://';
    var sock;
    try {
      sock = new window.WebSocket(proto + window.location.host + '/api/v1/stream?since=' + cursor);
    } catch (e) {
      schedule();
      return;
    }
    ws = sock;
    sock.onmessage = function (msg) {
      var ev;
      try { ev = JSON.parse(msg.data); } catch (e) { return; }
      if (!ev) { return; }
      if (typeof ev.cursor === 'number' && ev.cursor > cursor) { cursor = ev.cursor; }
      if (ev.type === 'hello') { retry = 0; showStatus(false); loadRoomStatus(); sendPresence(); noticeBuild(ev.build, true); return; }
      try { handle(ev); } catch (e) {}
    };
    sock.onclose = function () {
      if (ws === sock) { ws = null; }
      showStatus(true);
      schedule();
    };
    sock.onerror = function () {
      try { sock.close(); } catch (e) {}
    };
  }

  function schedule() {
    if (retryTimer) { return; }
    var delay = Math.min(30000, 1000 * Math.pow(2, retry)) + Math.floor(Math.random() * 1000);
    retry = Math.min(retry + 1, 5);
    retryTimer = window.setTimeout(function () { retryTimer = null; connect(); }, delay);
  }

  // ── away notifications (docs/notifications.md) ───────────────────────
  // The page tells the server whether it is visible, on load, on every
  // change and every 30 s as a heartbeat; a person with no visible page is
  // away. Coming back (load, or the tab turning visible) is Clear.
  var notify = shell && attr(shell, 'data-notify') === '1';
  var timeZone = '';
  try { timeZone = (window.Intl && window.Intl.DateTimeFormat().resolvedOptions().timeZone) || ''; } catch (e) {}

  function sendPresence() {
    if (!ws || ws.readyState !== 1) { return; }
    // A room's chat at its latest messages is "viewing" the room: its
    // messages make no feed entries (0030).
    var viewing = pageKind === 'chat' && roomID && !gapped() ? roomID : '';
    try { ws.send(JSON.stringify({ type: 'presence', visible: !d.hidden, room: viewing })); } catch (e) {}
  }
  function clearNotifications() {
    if (!notify || d.hidden) { return; }
    api('POST', '/api/v1/notifications/clear', { timezone: timeZone }, function () {});
    closeShownNotifications();
  }

  if (notify) {
    clearNotifications();
    on(d, 'visibilitychange', function () {
      sendPresence();
      if (!d.hidden) {
        clearNotifications();
        if (pageKind !== 'chat') { unseen = 0; }
        setTitle();
      }
    });
    if (live) { window.setInterval(sendPresence, 30000); }
    // The profile form starts with the browser's zone when none is stored.
    var tzInput = $('[data-notify-tz]');
    if (tzInput && !tzInput.value && timeZone) { tzInput.value = timeZone; }
  }

  // ── Web Push (0028, docs/notifications.md#web-push) ──────────────────
  // Kampanile's subscribe module does the browser's part (js/push.js).
  // withPush runs fn with it: now, or once it has loaded.
  function withPush(fn) {
    if (window.agoraPush) { fn(window.agoraPush); return; }
    on(d, 'agora:push', function () { fn(window.agoraPush); });
  }

  // closeShownNotifications closes this browser's push notifications and
  // its app badge: the person is back. It never registers the worker.
  function closeShownNotifications() {
    withPush(function (push) { push.closeShown(); });
  }

  // Signing out leaves nothing of the person's in this browser (0251): their
  // unsent drafts go, and notifications are turned off, here and on the
  // server. It never holds up signing out for more than two seconds.
  each($$('form[action="/auth/logout"]'), function (form) {
    on(form, 'submit', function (e) {
      if (signedOut) { return; }
      signedOut = true;
      var ls = store();
      try {
        for (var i = ls ? ls.length - 1 : -1; i >= 0; i--) {
          var k = ls.key(i);
          if (k && k.indexOf(draftPrefix) === 0) { ls.removeItem(k); }
        }
      } catch (err) {}
      if (!window.agoraPush || !window.agoraPush.support().ok) { return; }
      e.preventDefault();
      var left = false;
      function leave() { if (!left) { left = true; form.submit(); } }
      setTimeout(leave, 2000);
      try {
        window.agoraPush.unsubscribe().then(function (endpoint) {
          if (!endpoint) { leave(); return; }
          api('DELETE', '/api/v1/push/subscriptions?endpoint=' + enc(endpoint), null, leave);
        })['catch'](leave);
      } catch (err) { leave(); }
    });
  });

  // The Push notifications card on the profile page: turn notifications on
  // or off for this browser. Permission is asked only from the button.
  (function pushCard() {
    var card = $('[data-push="1"]');
    if (!card) { return; }
    var status = $('[data-push-status]', card);
    var buttons = $('[data-push-buttons]', card);
    var onBtn = $('[data-push-subscribe]', card);
    var offBtn = $('[data-push-unsubscribe]', card);
    var key = attr(card, 'data-push-key');
    remove($('[data-push-nojs]', card));
    function say(msg) { text(status, msg); status.hidden = !msg; }
    function show(sub) {
      buttons.hidden = false;
      onBtn.hidden = !!sub;
      offBtn.hidden = !sub;
      each($$('[data-push-endpoint]', card), function (row) {
        var mark = $('[data-push-this]', row);
        if (mark) { mark.hidden = !(sub && attr(row, 'data-push-endpoint') === sub.endpoint); }
      });
    }
    function known(sub) {
      if (!sub) { return false; }
      var hit = false;
      each($$('[data-push-endpoint]', card), function (row) { hit = hit || attr(row, 'data-push-endpoint') === sub.endpoint; });
      return hit;
    }
    // unavailable says why notifications can't be turned on here.
    function unavailable(reason) {
      if (reason === 'ios-home-screen') {
        // iOS shows web notifications only for the Home Screen app.
        $('[data-push-ios]', card).hidden = false;
      } else if (reason === 'denied') {
        say('Notifications are blocked for Agora in this browser’s settings. Allow them there, then reload this page.');
      } else {
        say('This browser can’t receive push notifications from Agora.');
      }
    }
    function failed(e) {
      onBtn.disabled = false;
      offBtn.disabled = false;
      var code = e && e.code;
      say(code === 'denied' ? 'Notifications are blocked for Agora in this browser’s settings.'
        : code === 'dismissed' ? 'Notifications stay off.'
        : (e && e.message) || 'Notifications could not be turned on. Try again.');
    }

    // A browser without module scripts has no push either.
    if (!('noModule' in d.createElement('script')) || !hasFetch) { unavailable(''); return; }

    withPush(function (push) {
      var can = push.support();
      if (!can.ok) { unavailable(can.reason); return; }

      push.current().then(function (sub) {
        // A browser subscription the server doesn't know (removed in the
        // list) counts as off; turning on again sends it anew.
        show(known(sub) ? sub : null);
      })['catch'](function () { show(null); });

      on(onBtn, 'click', function () {
        onBtn.disabled = true;
        say('');
        // Right away, in the click: Safari allows the permission prompt,
        // which subscribe opens first, only then.
        push.subscribe(key).then(function (sub) {
          api('POST', '/api/v1/push/subscriptions', sub, function (err) {
            if (err) { failed(err); return; }
            window.location.href = '/settings/profile?done=push-on#p-push';
          });
        })['catch'](failed);
      });

      on(offBtn, 'click', function () {
        offBtn.disabled = true;
        push.unsubscribe().then(function (endpoint) {
          if (!endpoint) { window.location.reload(); return; }
          api('DELETE', '/api/v1/push/subscriptions?endpoint=' + enc(endpoint), null, function () {
            window.location.href = '/settings/profile?done=push-removed#p-push';
          });
        })['catch'](failed);
      });
    });
  })();

  // ── notifications feed (0030, docs/notifications.md#feed) ────────────
  // The bell links to /notifications. On wide screens it opens the panel
  // instead, filled from /notifications/list (server-rendered). Live
  // events update the bell's count and reload an open list; new entries
  // are announced politely. Read entries leave when their time is up.
  var feedPanel = $('[data-feed-panel]');
  var feedPanelList = $('[data-feed-panel-list]');
  var feedPage = $('[data-feed-page]');
  var feedAnnounce = $('[data-feed-announce]');
  var feedBells = $$('[data-feed-bell]');
  var feedFrom = null;

  function wide() { return !window.matchMedia || window.matchMedia('(min-width: 801px)').matches; }

  function setFeedCount(n) {
    n = Math.max(0, parseInt(n, 10) || 0);
    each(feedBells, function (b) {
      b.setAttribute('aria-label', 'Notifications' + (n > 0 ? ', ' + n + ' unread' : ''));
      var c = $('[data-feed-count]', b);
      if (c) { c.textContent = String(n); c.hidden = n === 0; }
    });
  }

  // dropExpired takes out read entries whose time in the feed is over.
  function dropExpired() {
    var now = new Date().getTime();
    var emptied = false;
    each($$('[data-feed-list] > li[data-hide-at]'), function (li) {
      if ((parseInt(attr(li, 'data-hide-at'), 10) || 0) <= now) {
        var list = li.parentNode;
        remove(li);
        if (list && !$('li', list)) { emptied = true; }
      }
    });
    // An emptied list shows its empty state from the server.
    if (emptied) { reloadFeed(); }
  }

  var feedLoading = false;
  var feedAgain = false;
  function reloadFeed() {
    if (feedLoading) { feedAgain = true; return; }
    var panelOpen = feedPanel && !feedPanel.hidden;
    if (!panelOpen && !feedPage) { return; }
    feedLoading = true;
    getHTML('/notifications/list' + (feedPage ? window.location.search : ''), function (html) {
      feedLoading = false;
      if (html !== null) {
        if (feedPage) { feedPage.innerHTML = html; }
        if (feedPanel && !feedPanel.hidden && feedPanelList) { feedPanelList.innerHTML = html; }
        dropExpired();
      }
      if (feedAgain) { feedAgain = false; reloadFeed(); }
    });
  }

  function feedEvent(type, data) {
    if (typeof data.unread === 'number') { setFeedCount(data.unread); }
    if (type === 'feed.updated' && data['new'] && feedAnnounce) {
      // The room and sender come from the server; textContent keeps them
      // text. Emptying first makes a repeat announcement heard again.
      feedAnnounce.textContent = '';
      window.setTimeout(function () {
        feedAnnounce.textContent = 'New activity in #' + (data.room || 'a room') + (data.sender ? ' from ' + data.sender : '') + '.';
      }, 50);
    }
    // Read on another page or device: the sidebar's counts follow.
    if (type === 'feed.read') { refreshSidebar(); }
    reloadFeed();
  }

  function openFeed(bell) {
    feedPanel.hidden = false;
    feedFrom = bell;
    each(feedBells, function (b) { b.setAttribute('aria-expanded', 'true'); });
    reloadFeed();
    var title = $('#feed-panel-title');
    if (title && title.focus) { title.focus(); }
  }
  function closeFeed(refocus) {
    if (!feedPanel || feedPanel.hidden) { return; }
    feedPanel.hidden = true;
    each(feedBells, function (b) { b.setAttribute('aria-expanded', 'false'); });
    if (refocus && feedFrom && feedFrom.focus) { feedFrom.focus(); }
  }

  if (feedPanel && hasFetch && !feedPage) {
    each(feedBells, function (b) {
      b.setAttribute('aria-controls', 'feed-panel');
      b.setAttribute('aria-expanded', 'false');
      on(b, 'click', function (e) {
        // Phones go to the page; so does a click that opens a new tab.
        if (!wide() || e.metaKey || e.ctrlKey || e.shiftKey) { return; }
        e.preventDefault();
        if (feedPanel.hidden) { openFeed(b); } else { closeFeed(false); }
      });
    });
    on($('[data-feed-close]', feedPanel), 'click', function () { closeFeed(true); });
    on(d, 'keydown', function (e) {
      if ((e.key === 'Escape' || e.key === 'Esc' || e.keyCode === 27) && !feedPanel.hidden) { closeFeed(true); }
    });
    on(d, 'click', function (e) {
      if (feedPanel.hidden || closest(e.target, '[data-feed-panel]') || closest(e.target, '[data-feed-bell]')) { return; }
      closeFeed(false);
    });
    on(window, 'resize', function () { if (!wide()) { closeFeed(false); } });
  }

  on($('[data-feed-read-all]'), 'click', function () {
    var btn = this;
    btn.disabled = true;
    api('POST', '/api/v1/feed/read-all', {}, function (err, data) {
      btn.disabled = false;
      if (err) { return; }
      if (data && typeof data.unread === 'number') { setFeedCount(data.unread); }
      reloadFeed();
      refreshSidebar();
    });
  });

  if (feedPanel || feedPage) { window.setInterval(dropExpired, 15000); }

  if (live) {
    connect();
    on(window, 'online', function () { retry = 0; if (!ws) { connect(); } });
    on(d, 'visibilitychange', function () { if (!d.hidden && !ws) { retry = 0; connect(); } });
  }
})();
