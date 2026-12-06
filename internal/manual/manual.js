// Ulmetry manual: Copy buttons on code blocks and the phone menu.
(function () {
  'use strict';
  document.addEventListener('click', function (e) {
    var btn = e.target.closest && e.target.closest('.code .copy');
    if (btn) {
      var code = btn.parentNode.querySelector('code');
      if (code && navigator.clipboard) {
        navigator.clipboard.writeText(code.textContent).then(function () {
          btn.textContent = 'Copied';
          setTimeout(function () { btn.textContent = 'Copy'; }, 1500);
        });
      }
      return;
    }
    var menu = e.target.closest && e.target.closest('.menu');
    if (menu) {
      var side = document.getElementById('side');
      var open = side.classList.toggle('open');
      menu.setAttribute('aria-expanded', open ? 'true' : 'false');
    }
  });
})();
