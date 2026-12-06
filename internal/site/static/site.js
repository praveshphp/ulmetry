// Ulmetry public site: the mobile menu, the Product menu and the pricing
// estimate. Everything works without this file except those three.
(function () {
  'use strict';

  // (The theme chosen in the dashboard is applied by a one-line script in
  // the page's <head>, before anything is drawn.)

  function ready(fn) {
    if (document.readyState !== 'loading') fn();
    else document.addEventListener('DOMContentLoaded', fn);
  }

  ready(function () {
    // Mobile menu.
    var menuBtn = document.querySelector('.menu-btn');
    var nav = document.getElementById('nav');
    if (menuBtn && nav) {
      menuBtn.addEventListener('click', function () {
        var open = nav.classList.toggle('open');
        menuBtn.setAttribute('aria-expanded', open ? 'true' : 'false');
      });
    }

    // Product menu: opens on click, closes on Escape or a click elsewhere.
    var drop = document.querySelector('.nav-drop');
    if (drop) {
      var setOpen = function (open) { drop.setAttribute('aria-expanded', open ? 'true' : 'false'); };
      drop.addEventListener('click', function (e) {
        e.stopPropagation();
        setOpen(drop.getAttribute('aria-expanded') !== 'true');
      });
      document.addEventListener('click', function (e) {
        if (!drop.parentNode.contains(e.target)) setOpen(false);
      });
      document.addEventListener('keydown', function (e) {
        if (e.key === 'Escape' && drop.getAttribute('aria-expanded') === 'true') { setOpen(false); drop.focus(); }
      });
    }

    estimator();
  });

  // Pricing estimate: the same arithmetic as the server's bill estimate
  // (internal/billing EstimateBill): monthly fee plus usage above what's
  // included. Prices are in cents in data-* attributes.
  function estimator() {
    var form = document.getElementById('estimate');
    if (!form) return;
    var rows = form.querySelectorAll('[data-plan]');
    function num(name) {
      var v = parseFloat(form.elements[name].value);
      return isFinite(v) && v > 0 ? v : 0;
    }
    function int(el, key) { return parseInt(el.getAttribute('data-' + key), 10) || 0; }
    function money(sym, cents) {
      var v = Math.round(cents) / 100;
      return sym + v.toLocaleString(undefined, { minimumFractionDigits: v % 1 ? 2 : 0, maximumFractionDigits: 2 });
    }
    function update() {
      var hosts = Math.floor(num('hosts')), gb = num('logs'), spans = num('spans');
      for (var i = 0; i < rows.length; i++) {
        var r = rows[i];
        var total = int(r, 'monthly');
        total += Math.max(0, hosts - int(r, 'inc-host')) * int(r, 'host');
        total += Math.max(0, gb - int(r, 'inc-gb')) * int(r, 'gb');
        total += Math.max(0, spans - int(r, 'inc-spans')) * int(r, 'spans');
        r.querySelector('output').textContent = money(r.getAttribute('data-sym'), total) + ' a month';
      }
    }
    form.addEventListener('input', update);
    update();
  }
})();
