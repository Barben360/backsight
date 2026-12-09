'use strict';
// Test-only (never embedded): TestScriptBehaviourInChrome injects it after
// copy.js. The URL fragment #s=<name> picks the scenario; it drives copy.js
// with synthetic events and writes what it saw on body[data-result].
(function () {
  var name = (location.hash.match(/s=([a-z]+)/) || [])[1];
  if (!name) {
    return;
  }
  var b = document.body;
  function out(s) {
    b.setAttribute('data-result', s);
  }
  function key(k, opts, target) {
    var o = opts || {};
    o.key = k;
    o.bubbles = true;
    o.cancelable = true;
    (target || document.body).dispatchEvent(new KeyboardEvent('keydown', o));
  }
  function desc(e) {
    return e ? e.tagName.toLowerCase() + '.' + e.className.replace(/ /g, '+') + (e.name ? '[' + e.name + ']' : '') : 'none';
  }
  function q(sel) {
    return document.querySelector(sel);
  }
  function clip(fn) {
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: fn } });
  }
  // A modifier test: nothing may follow; the page must stay.
  function stay(first, second) {
    return function () {
      out('sent');
      key('g', first);
      key('q', second);
      setTimeout(function () { out('stayed'); }, 300);
    };
  }
  var S = {
    gq: function () { out('sent'); key('g'); key('q'); },
    refresh: function () { out('sent'); key('r'); },
    ctrl: stay({ ctrlKey: true }),
    alt: stay({ altKey: true }),
    meta: stay({ metaKey: true }),
    ctrlq: stay({}, { ctrlKey: true }),
    slow: function () {
      out('sent');
      key('g');
      setTimeout(function () {
        key('q');
        setTimeout(function () { out('stayed'); }, 100);
      }, 1500);
    },
    typing: function () {
      var d = q('details.proj');
      var i = d.querySelector('input[name=project]');
      d.open = true;
      i.focus();
      out('sent');
      key('g', {}, i);
      key('q', {}, i);
      setTimeout(function () { out('stayed'); }, 300);
    },
    slash: function () {
      key('/');
      out('open=' + q('details.proj').open + ';focus=' + desc(document.activeElement));
    },
    help: function () {
      var d = q('dialog.keys');
      var before = q('a.refresh-t');
      before.focus();
      key('?', { shiftKey: true });
      var opened = d.open + ':' + desc(document.activeElement);
      key('Escape');
      setTimeout(function () {
        out('opened=' + opened + ';closed=' + !d.open + ';focus=' + desc(document.activeElement) + ';before=' + desc(before));
      }, 100);
    },
    closed: function () {
      var d = q('dialog.keys');
      var before = getComputedStyle(d).display;
      key('?', { shiftKey: true });
      out('closed=' + before + ';open=' + getComputedStyle(d).display);
    },
    modal: function () {
      var d = q('dialog.keys');
      var before = q('a.refresh-t');
      before.focus();
      key('?', { shiftKey: true });
      var btn = document.activeElement;
      // Under the modal: ? again must not move the return point; /, g q
      // and r must do nothing.
      key('?', { shiftKey: true }, btn);
      key('/', {}, btn);
      key('g', {}, btn);
      key('q', {}, btn);
      key('r', {}, btn);
      var proj = q('details.proj').open;
      key('Escape', {}, btn);
      setTimeout(function () {
        out('proj=' + proj + ';closed=' + !d.open + ';focus=' + desc(document.activeElement));
      }, 300);
    },
    copyid: function () {
      clip(function () { return Promise.reject(new Error('refused')); });
      var btn = q('button.copy[data-copy]');
      btn.click();
      setTimeout(function () {
        out('label=' + btn.textContent.trim() + ';sel=' + window.getSelection().toString().length);
      }, 300);
    },
    nodialog: function () {
      key('?', { shiftKey: true });
      out('dialog=' + !!q('dialog') + ';button=' + !!q('button.keyhint-btn'));
    },
    footer: function () {
      var d = q('dialog.keys');
      var btn = q('button.keyhint-btn');
      var hidden = btn.hidden;
      btn.focus();
      btn.click();
      var opened = d.open + ':' + desc(document.activeElement);
      d.querySelector('button').click();
      setTimeout(function () {
        out('hidden=' + hidden + ';opened=' + opened + ';closed=' + !d.open + ';focus=' + desc(document.activeElement) + ';btn=' + desc(btn));
      }, 100);
    },
    cal: function () {
      var tip = q('p.hm-tip');
      var first = q('a.hm-c[tabindex="0"]');
      first.focus();
      // The tab stop is today, the last day: start from the first day, so
      // that a week forward and a day forward both have a day to land on.
      key('Home', {}, first);
      first = document.activeElement;
      function at(prefix, prev) {
        var cur = document.activeElement;
        return prefix + ':' + cur.getAttribute('href') + ':' + cur.getAttribute('tabindex') + ':' + prev.getAttribute('tabindex') +
          ':tip=' + (tip.textContent === cur.getAttribute('aria-label') ? 'ok' : 'bad');
      }
      key('ArrowRight', {}, first);
      var r = at('right', first);
      var second = document.activeElement;
      key('ArrowDown', {}, second);
      var d = at('down', second);
      var third = document.activeElement;
      key('End', {}, third);
      var e = at('end', third);
      var last = document.activeElement;
      key('Home', {}, last);
      out([r, d, e, at('home', last), 'zeros=' + document.querySelectorAll('a.hm-c[tabindex="0"]').length].join(';'));
    },
    calg: function () {
      var day = q('a.hm-c[tabindex="0"]');
      day.focus();
      out('sent');
      key('g', {}, day);
      key('q', {}, day);
    },
    calhelp: function () {
      var day = q('a.hm-c[tabindex="0"]');
      day.focus();
      key('?', { shiftKey: true }, day);
      var opened = q('dialog.keys').open;
      key('Escape', {}, document.activeElement);
      setTimeout(function () {
        out('opened=' + opened + ';closed=' + !q('dialog.keys').open + ';focus=' + desc(document.activeElement));
      }, 100);
    },
    copyfail: function () {
      clip(function () { return Promise.reject(new Error('refused')); });
      var btn = q('button.copy[data-copy]');
      btn.click();
      setTimeout(function () {
        out('open=' + q('details.summary-text').open + ';label=' + btn.textContent.trim());
      }, 300);
    },
    // Every part of a tile's head stays inside the tile's padding: the tiles whose head runs past its right
    // edge, with by how much ("ok" when none).
    tilefit: function () {
      var bad = [];
      document.querySelectorAll('article.tile').forEach(function (tile) {
        var r = tile.getBoundingClientRect();
        var edge = r.right - parseFloat(getComputedStyle(tile).paddingRight) - parseFloat(getComputedStyle(tile).borderRightWidth);
        // the head, its title and chips, and the info button (not its popover, which docks where it fits)
        tile.querySelectorAll('.tile-top, .tile-top .tile-name, .tile-top .chip, .tile-top details.info > summary').forEach(function (e) {
          var over = e.getBoundingClientRect().right - edge;
          if (over > 0.5 && e.getClientRects().length) {
            bad.push(tile.getAttribute('aria-labelledby') + ':' + desc(e) + ':' + over.toFixed(1));
          }
        });
      });
      out(bad.length ? bad.join(',') : 'ok');
    },
    // Every popover, CLI and ⓘ, opened one at a time. From 900 px it opens just under its button, its right or
    // left edge on the button's, and a tile's stays inside the window (a card's button sits at the card's right,
    // bar a head that wraps it to a new line); under 900 px it docks at the window's foot, 16 px from three
    // edges. Either way nothing covers it. The ones that do not, with where they opened ("ok;cli=N;info=N" when
    // none, N the popovers checked).
    popanchor: function () {
      var bad = [], n = { cli: 0, info: 0 };
      var vw = document.documentElement.clientWidth, vh = window.innerHeight;
      var docked = vw < 900;
      function px(v) { return v.toFixed(0); }
      document.querySelectorAll('main details.cli, main details.info').forEach(function (d, i) {
        var s = d.querySelector(':scope > summary'), pop = d.querySelector(':scope > .pop');
        if (!s.getClientRects().length) {
          return; // not shown at this width
        }
        document.querySelectorAll('details[open]').forEach(function (o) { o.open = false; });
        d.open = true;
        s.scrollIntoView({ block: 'center' });
        var sr = s.getBoundingClientRect(), pr = pop.getBoundingClientRect();
        var kind = d.classList.contains('cli') ? 'cli' : 'info';
        n[kind]++;
        var where = [];
        if (docked) {
          if (Math.abs(pr.left - 16) > 1 || pr.right > vw - 15 || Math.abs(pr.bottom - (vh - 16)) > 1) {
            where.push('dock=' + px(pr.left) + '..' + px(pr.right) + 'x' + px(pr.top) + '..' + px(pr.bottom) + '/' + vw + 'x' + vh);
          }
        } else {
          var gap = pr.top - sr.bottom;
          if (gap < 0 || gap > 16) { // 6 px, and the CLI box's own 8 px margin
            where.push('gap=' + px(gap));
          }
          if (Math.abs(pr.right - sr.right) > 1 && Math.abs(pr.left - sr.left) > 1) {
            where.push('edge=' + px(pr.left) + '..' + px(pr.right) + '~' + px(sr.left) + '..' + px(sr.right));
          }
          if (d.closest('article.tile') && (pr.left < -0.5 || pr.right > vw + 0.5)) {
            where.push('x=' + px(pr.left) + '..' + px(pr.right) + '/' + vw);
          }
        }
        var top = document.elementFromPoint((Math.max(pr.left, 0) + Math.min(pr.right, vw)) / 2, Math.min(pr.top + 8, vh - 1));
        if (!top || !pop.contains(top)) {
          where.push('covered=' + desc(top));
        }
        if (where.length) {
          var box = d.closest('[aria-labelledby]');
          bad.push(kind + '#' + i + '@' + (box ? box.getAttribute('aria-labelledby') : '?') + ':' + where.join('+'));
        }
        d.open = false;
      });
      out(bad.length ? bad.join(',') : 'ok;cli=' + n.cli + ';info=' + n.info);
    },
    copyok: function () {
      var got = '';
      clip(function (t) { got = t; return Promise.resolve(); });
      var btn = q('button.copy[data-copy]');
      btn.click();
      setTimeout(function () {
        out('text=' + got + ';open=' + q('details.summary-text').open + ';label=' + btn.textContent.trim());
      }, 300);
    },
    // The waiting bar (issue 374). A listener on window, which runs after
    // copy.js's on document, cancels each navigation so the page stays to
    // be read; each scenario says the bar's computed display before and
    // after.
    waitlink: wait(function () { q('nav.nav a[href^="/quality"]').click(); }),
    waitmod: wait(function () {
      q('nav.nav a[href^="/quality"]').dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, ctrlKey: true }));
    }),
    waitskip: wait(function () { q('a.skip').click(); }),
    waithash: wait(function () { link({ href: '#' }).click(); }),
    waitdownload: wait(function () { link({ href: '/quality', download: '' }).click(); }),
    waitblank: wait(function () { link({ href: '/quality', target: '_blank' }).click(); }),
    waitcross: wait(function () { link({ href: 'https://example.invalid/' }).click(); }),
    waitsubmit: wait(function () { q('details.proj form').requestSubmit(); }),
    // Leaving the page (pagehide) and Esc (the browser's stop) hide it.
    waitleave: wait(function () {
      q('nav.nav a[href^="/quality"]').click();
      var shown = getComputedStyle(q('.navwait')).display;
      window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true }));
      return ';shown=' + shown;
    }),
    waitesc: wait(function () {
      q('nav.nav a[href^="/quality"]').click();
      var shown = getComputedStyle(q('.navwait')).display;
      key('Escape');
      return ';shown=' + shown;
    }),
    // The cap: the fade-out's clock moved to its end hides it; a new click
    // starts it over.
    waitcap: wait(function () {
      var bar = q('.navwait');
      var a = q('nav.nav a[href^="/quality"]');
      a.click();
      var shown = getComputedStyle(bar).visibility;
      var end = 0;
      bar.getAnimations().forEach(function (an) {
        if (an.animationName === 'navwait-out') {
          end = an.effect.getComputedTiming().endTime;
          an.currentTime = end;
        }
      });
      var capped = getComputedStyle(bar).visibility;
      a.click();
      return ';shown=' + shown + ';cap=' + end + ';capped=' + capped + ';again=' + getComputedStyle(bar).visibility;
    }),
    // A keyboard shortcut navigates with location.assign, which no listener
    // can cancel: window.stop() ends it before the page goes.
    waitkey: wait(function () {
      key('g');
      key('q');
      window.stop();
    })
  };
  // link is a new link in the page, with attrs.
  function link(attrs) {
    var a = document.createElement('a');
    Object.keys(attrs).forEach(function (k) { a.setAttribute(k, attrs[k]); });
    a.textContent = 'test link';
    document.body.appendChild(a);
    return a;
  }
  function wait(act) {
    return function () {
      window.addEventListener('click', function (e) { e.preventDefault(); });
      window.addEventListener('submit', function (e) { e.preventDefault(); });
      var bar = q('.navwait');
      var before = getComputedStyle(bar).display;
      var more = act() || '';
      out('before=' + before + ';after=' + getComputedStyle(bar).display + more);
    };
  }
  document.addEventListener('DOMContentLoaded', function () {
    setTimeout(S[name], 0);
  });
})();
