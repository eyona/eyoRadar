// Status module, inside its iframe: refreshes itself, and tells the page that
// shows it how tall it is. When the node stops answering it says 0, and the
// module hides rather than show an old "ok".
(function () {
  'use strict';
  var EVERY = 30000, MAX_MISSES = 3, misses = 0;
  function tell(height) { if (window.parent !== window) window.parent.postMessage({eyoradar: height}, '*'); }
  function size() {
    var m = document.getElementById('module');
    tell(document.body.hidden ? 0 : Math.ceil(m.getBoundingClientRect().height));
  }
  function refresh() {
    fetch(location.href, {credentials: 'omit', cache: 'no-store'}).then(function (r) {
      if (!r.ok) throw new Error(r.status);
      return r.text();
    }).then(function (html) {
      var next = new DOMParser().parseFromString(html, 'text/html').getElementById('module');
      if (!next) throw new Error('no module');
      misses = 0;
      document.getElementById('module').replaceWith(next);
      document.body.hidden = false;
      size();
    }).catch(function () {
      if (++misses >= MAX_MISSES) { document.body.hidden = true; size(); }
    });
  }
  size();
  window.addEventListener('load', size);
  window.addEventListener('resize', size);
  [200, 1000, 3000].forEach(function (ms) { setTimeout(size, ms); }); // a page slow to listen
  setInterval(refresh, EVERY);
})();
