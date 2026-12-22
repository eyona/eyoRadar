// eyoRadar charts — time series drawn in the browser at the size they are
// shown, Grafana-style: a crosshair with a dot on every series and a tooltip
// listing their values, the same crosshair echoed on every chart of the page,
// and a legend (mean, max, last) that isolates a series on click.
//
// The server sends each chart as JSON inside <figure class="tchart">
// (internal/web/chart.go). htmx replaces the page fragment periodically:
// charts are rebuilt after each swap, keeping hidden series and the hover.
(function () {
  'use strict';
  var NS = 'http://www.w3.org/2000/svg';
  var live = [];       // charts on the page
  var hidden = {};     // chart id -> {series name: true}, survives refreshes
  var pointer = null;  // last pointer position (client px), to restore the hover after a swap

  function svg(tag, attrs, parent) {
    var e = document.createElementNS(NS, tag);
    for (var k in attrs) e.setAttribute(k, attrs[k]);
    if (parent) parent.appendChild(e);
    return e;
  }
  function html(tag, cls, parent, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined) e.textContent = text;
    if (parent) parent.appendChild(e);
    return e;
  }

  // ---- formatting ----
  function fmt(v, unit) {
    if (v === null || v === undefined || isNaN(v)) return '—';
    if (unit === 'ms') {
      if (v >= 10000) return (v / 1000).toFixed(1) + ' s';
      if (v >= 1000) return (v / 1000).toFixed(2) + ' s';
      if (v >= 10) return Math.round(v) + ' ms';
      return v.toFixed(1) + ' ms';
    }
    return String(Math.round(v * 100) / 100);
  }
  function fmtAxis(v, unit) {
    if (unit === 'ms') {
      if (v === 0) return '0';
      if (v >= 1000) return +(v / 1000).toFixed(2) + ' s';
      return +v.toFixed(1) + ' ms';
    }
    return String(+v.toFixed(2));
  }
  function pad(n) { return n < 10 ? '0' + n : '' + n; }
  function hhmm(d) { return pad(d.getHours()) + ':' + pad(d.getMinutes()); }
  function ddmm(d) { return pad(d.getDate()) + '/' + pad(d.getMonth() + 1); }
  var DAYS = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
  function stamp(t) { var d = new Date(t); return DAYS[d.getDay()] + ' ' + ddmm(d) + ' ' + hhmm(d); }

  // ---- scales ----
  // niceStep rounds a raw step to 1, 2, 2.5 or 5 × 10ⁿ.
  function niceStep(raw) {
    var p = Math.pow(10, Math.floor(Math.log10(raw))), m = raw / p;
    return (m <= 1 ? 1 : m <= 2 ? 2 : m <= 2.5 ? 2.5 : m <= 5 ? 5 : 10) * p;
  }
  var MIN = 60e3, HOUR = 3600e3, DAY = 86400e3;
  var TIME_STEPS = [MIN, 5 * MIN, 10 * MIN, 15 * MIN, 30 * MIN, HOUR, 2 * HOUR, 3 * HOUR, 6 * HOUR, 12 * HOUR, DAY, 2 * DAY, 7 * DAY, 14 * DAY, 30 * DAY];
  // timeTicks: local-time aligned ticks, at most one per ~90px.
  function timeTicks(start, end, width) {
    var span = end - start, maxTicks = Math.max(2, Math.floor(width / 90)), step = TIME_STEPS[TIME_STEPS.length - 1];
    for (var i = 0; i < TIME_STEPS.length; i++) if (span / TIME_STEPS[i] <= maxTicks) { step = TIME_STEPS[i]; break; }
    var d0 = new Date(start); d0.setHours(0, 0, 0, 0);
    var base = d0.getTime(), out = [];
    if (step >= DAY) {
      for (var d = new Date(base); d.getTime() <= end; d.setDate(d.getDate() + step / DAY))
        if (d.getTime() >= start) out.push({t: d.getTime(), label: ddmm(d)});
    } else {
      for (var t = base + Math.ceil((start - base) / step) * step; t <= end; t += step) {
        var dt = new Date(t);
        out.push({t: t, label: dt.getHours() === 0 && dt.getMinutes() === 0 ? ddmm(dt) : hhmm(dt)});
      }
    }
    return out;
  }

  // ---- data helpers ----
  // nearest returns the index of the point closest to t (points sorted by time).
  function nearest(pts, t) {
    var lo = 0, hi = pts.length - 1;
    if (hi < 0) return -1;
    while (hi - lo > 1) { var mid = (lo + hi) >> 1; if (pts[mid][0] < t) lo = mid; else hi = mid; }
    return Math.abs(pts[lo][0] - t) <= Math.abs(pts[hi][0] - t) ? lo : hi;
  }
  // typicalStep is the median gap between points: a gap much wider is a hole
  // in the data, drawn as a break rather than a straight line across it.
  function typicalStep(series) {
    var gaps = [];
    series.forEach(function (s) { for (var i = 1; i < s.points.length; i++) gaps.push(s.points[i][0] - s.points[i - 1][0]); });
    if (!gaps.length) return 0;
    gaps.sort(function (a, b) { return a - b; });
    return gaps[gaps.length >> 1];
  }

  function Chart(fig) {
    this.fig = fig;
    this.spec = JSON.parse(fig.querySelector('script[type="application/json"]').textContent);
    this.id = this.spec.id;
    this.key = String(this.id).replace(/[^A-Za-z0-9_-]/g, '-'); // safe in url(#…)
    this.step = typicalStep(this.spec.series);
    this.events = (this.spec.events || []).slice().sort(function (a, b) { return a.t - b.t; });
    this.plot = html('div', 'tchart-plot', fig);
    this.plot.style.height = this.spec.height + 'px';
    this.tip = html('div', 'tchart-tip', this.plot);
    this.tip.hidden = true;
    if (this.spec.legend === 'calcs') this.legend = html('div', 'tchart-legend', fig);
    fig.classList.add('tchart-ready');
    var self = this;
    this.plot.addEventListener('pointermove', function (e) {
      var r = self.plot.getBoundingClientRect();
      self.hover(e.clientX - r.left, e.clientY - r.top, true);
    });
    this.plot.addEventListener('pointerleave', function () { pointer = null; live.forEach(function (c) { c.clear(); }); });
    if (window.ResizeObserver) {
      this.ro = new ResizeObserver(function () { self.draw(); });
      this.ro.observe(this.plot);
    }
    this.draw();
  }

  Chart.prototype.isHidden = function (name) { return !!(hidden[this.id] || {})[name]; };
  Chart.prototype.visible = function () {
    var self = this;
    return this.spec.series.filter(function (s) { return !self.isHidden(s.name); });
  };

  Chart.prototype.draw = function () {
    var spec = this.spec, W = this.plot.clientWidth, H = spec.height;
    if (!W) return;
    var vis = this.visible(), stack = spec.kind === 'stack';

    // y extent: the highest point (or stack top), the thresholds that matter.
    var max = spec.minMax || 0, i, j;
    if (stack) {
      var tops = {};
      vis.forEach(function (s) { s.points.forEach(function (p) { tops[p[0]] = (tops[p[0]] || 0) + p[1]; }); });
      for (var k in tops) max = Math.max(max, tops[k]);
    } else {
      vis.forEach(function (s) { s.points.forEach(function (p) { max = Math.max(max, p[1]); }); });
    }
    if (max <= 0) max = 1;
    var nTicks = Math.max(2, Math.floor(H / 40)), yStep = niceStep(max / nTicks), yMax = Math.ceil(max / yStep) * yStep;
    if (yMax < max * 1.04) yMax += yStep; // headroom: a peak never touches the top edge
    var yTicks = [];
    for (var v = 0; v <= yMax + yStep / 2; v += yStep) yTicks.push(v);

    var labelW = 0;
    yTicks.forEach(function (v) { labelW = Math.max(labelW, fmtAxis(v, spec.unit).length); });
    var L = 10 + labelW * 6.4, R = 8, T = 6, B = 20;
    var x0 = L, x1 = W - R, y0 = T, y1 = H - B;
    var xAt = function (t) { return x0 + (x1 - x0) * (t - spec.start) / (spec.end - spec.start); };
    var yAt = function (v) { return y1 - (y1 - y0) * v / yMax; };
    this.geo = {x0: x0, x1: x1, y0: y0, y1: y1, xAt: xAt, yAt: yAt, W: W};

    if (this.svg) this.svg.remove();
    var root = svg('svg', {width: W, height: H, 'aria-hidden': 'true', class: 'tchart-svg'});
    this.plot.insertBefore(root, this.tip);
    this.svg = root;

    // grid: horizontal at the y ticks, vertical at the time ticks
    var grid = svg('g', {class: 'tchart-grid'}, root);
    yTicks.forEach(function (v) {
      var y = Math.round(yAt(v)) + .5;
      svg('line', {x1: x0, x2: x1, y1: y, y2: y}, grid);
      var tx = svg('text', {x: x0 - 8, y: y, 'text-anchor': 'end', 'dominant-baseline': 'middle'}, grid);
      tx.textContent = fmtAxis(v, spec.unit);
    });
    timeTicks(spec.start, spec.end, x1 - x0).forEach(function (tk) {
      var x = Math.round(xAt(tk.t)) + .5;
      svg('line', {x1: x, x2: x, y1: y0, y2: y1, class: 'v'}, grid);
      // a label near the right edge ends at the plot's edge, not past it
      var edge = x + 16 > x1;
      var tx = svg('text', {x: edge ? x1 : x, y: y1 + 14, 'text-anchor': edge ? 'end' : 'middle'}, grid);
      tx.textContent = tk.label;
    });

    var clipId = 'clip-' + this.key;
    var defs = svg('defs', {}, root);
    var clip = svg('clipPath', {id: clipId}, defs);
    svg('rect', {x: x0, y: y0 - 4, width: x1 - x0, height: y1 - y0 + 4}, clip);
    var layer = svg('g', {'clip-path': 'url(#' + clipId + ')'}, root);
    var gapMax = this.step * 3;

    if (stack) {
      // areas summed bottom-up, in series order; each top edge is drawn in the
      // full series color, over a lighter fill, to keep adjacent areas apart.
      var lower = {};
      vis.forEach(function (s) {
        var up = [], down = [];
        s.points.forEach(function (p) {
          var lo = lower[p[0]] || 0, hi = lo + p[1];
          up.push(xAt(p[0]).toFixed(1) + ',' + yAt(hi).toFixed(1));
          down.unshift(xAt(p[0]).toFixed(1) + ',' + yAt(lo).toFixed(1));
          lower[p[0]] = hi;
        });
        svg('polygon', {points: up.concat(down).join(' '), fill: s.color, 'fill-opacity': '.55', class: 'tchart-area'}, layer);
        svg('polyline', {points: up.join(' '), fill: 'none', stroke: s.color, 'stroke-width': 1.5, 'stroke-linejoin': 'round'}, layer);
      });
    } else {
      vis.forEach(function (s, si) {
        var gid = 'grad-' + this.key + '-' + si;
        var lg = svg('linearGradient', {id: gid, x1: 0, y1: 0, x2: 0, y2: 1}, defs);
        svg('stop', {offset: 0, 'stop-color': s.color, 'stop-opacity': vis.length > 1 ? .07 : .2}, lg);
        svg('stop', {offset: 1, 'stop-color': s.color, 'stop-opacity': 0}, lg);
        // segments split at holes in the data
        var segs = [], cur = [];
        s.points.forEach(function (p, pi) {
          if (pi && gapMax && p[0] - s.points[pi - 1][0] > gapMax) { segs.push(cur); cur = []; }
          cur.push(p);
        });
        segs.push(cur);
        segs.forEach(function (seg) {
          if (!seg.length) return;
          var line = seg.map(function (p) { return xAt(p[0]).toFixed(1) + ',' + yAt(p[1]).toFixed(1); });
          if (seg.length > 1) {
            svg('polygon', {points: xAt(seg[0][0]).toFixed(1) + ',' + y1 + ' ' + line.join(' ') + ' ' + xAt(seg[seg.length - 1][0]).toFixed(1) + ',' + y1, fill: 'url(#' + gid + ')'}, layer);
            svg('polyline', {points: line.join(' '), fill: 'none', stroke: s.color, 'stroke-width': 2, 'stroke-linejoin': 'round', 'stroke-linecap': 'round'}, layer);
          }
          if (spec.marks || seg.length === 1) seg.forEach(function (p) {
            svg('circle', {cx: xAt(p[0]), cy: yAt(p[1]), r: 3, fill: s.color, class: 'tchart-mark'}, layer);
          });
        });
      }, this);
    }

    (spec.thresholds || []).forEach(function (th) {
      if (th.value > yMax) return;
      var y = Math.round(yAt(th.value)) + .5;
      svg('line', {x1: x0, x2: x1, y1: y, y2: y, stroke: th.color, 'stroke-opacity': .7, 'stroke-dasharray': '4 4'}, root);
      var tx = svg('text', {x: x1 - 4, y: y - 4, 'text-anchor': 'end', fill: th.color, class: 'tchart-th'}, root);
      tx.textContent = th.label + ' ' + fmtAxis(th.value, spec.unit);
    });

    // events: a faint line across the plot and a tick on the time axis
    var ev = svg('g', {class: 'tchart-events'}, root);
    this.events.forEach(function (e) {
      if (e.t < spec.start || e.t > spec.end) return;
      var x = Math.round(xAt(e.t)) + .5;
      svg('line', {x1: x, x2: x, y1: y0, y2: y1, stroke: e.color, 'stroke-opacity': .22}, ev);
      svg('path', {d: 'M' + (x - 4) + ',' + (y1 + 1) + 'h8l-4,-6z', fill: e.color}, ev);
    });

    this.cross = svg('g', {class: 'tchart-cross', visibility: 'hidden'}, root);
    this.drawLegend();
    if (this.hoverT !== undefined) this.showAt(this.hoverT, this.hoverTip);
  };

  Chart.prototype.drawLegend = function () {
    if (!this.legend) return;
    var self = this, spec = this.spec;
    this.legend.textContent = '';
    var anyHidden = this.spec.series.some(function (s) { return self.isHidden(s.name); });
    spec.series.forEach(function (s) {
      var vals = s.points.map(function (p) { return p[1]; });
      var mean = vals.length ? vals.reduce(function (a, b) { return a + b; }, 0) / vals.length : null;
      var item = html('button', 'tchart-li' + (self.isHidden(s.name) ? ' off' : ''), self.legend);
      item.type = 'button';
      item.title = 'Click: show only ' + s.name + (anyHidden ? ' — click again: show all' : '');
      var sw = html('span', 'tchart-sw', item); sw.style.background = s.color;
      html('span', 'tchart-name', item, s.name);
      var calc = html('span', 'tchart-calcs', item);
      [['mean', mean], ['max', vals.length ? Math.max.apply(null, vals) : null], ['last', vals.length ? vals[vals.length - 1] : null]].forEach(function (c) {
        var e = html('span', '', calc); html('em', '', e, c[0]); e.appendChild(document.createTextNode(' ' + fmt(c[1], spec.unit)));
      });
      item.addEventListener('click', function () {
        var h = hidden[self.id] || {}, vis = self.visible();
        if (vis.length === 1 && vis[0].name === s.name) h = {};          // the isolated one: show all again
        else { h = {}; spec.series.forEach(function (o) { if (o.name !== s.name) h[o.name] = true; }); } // isolate
        hidden[self.id] = h;
        self.draw();
      });
    });
  };

  // hover maps a pointer position to the nearest point in time and shows it
  // here, with the tooltip, and as a bare crosshair on every other chart.
  Chart.prototype.hover = function (px, py, fromPointer) {
    var g = this.geo;
    if (!g || px < g.x0 - 4 || px > g.x1 + 4) { this.clear(); return; }
    var t = this.spec.start + (px - g.x0) / (g.x1 - g.x0) * (this.spec.end - this.spec.start);
    var best = null;
    this.visible().forEach(function (s) {
      var i = nearest(s.points, t);
      if (i >= 0 && (best === null || Math.abs(s.points[i][0] - t) < Math.abs(best - t))) best = s.points[i][0];
    });
    // an event under the pointer wins over a farther data point
    var evs = this.events.map(function (e) { return [e.t]; }), ei = nearest(evs, t);
    if (ei >= 0 && Math.abs(g.xAt(evs[ei][0]) - px) <= 6 && (best === null || Math.abs(evs[ei][0] - t) < Math.abs(best - t))) best = evs[ei][0];
    if (best === null) { this.clear(); return; }
    this.showAt(best, true, py);
    var self = this;
    live.forEach(function (c) { if (c !== self) c.showAt(best, false); });
    if (fromPointer) { var r = this.plot.getBoundingClientRect(); pointer = {x: r.left + px, y: r.top + py}; }
  };

  Chart.prototype.clear = function () {
    this.hoverT = undefined;
    if (this.cross) this.cross.setAttribute('visibility', 'hidden');
    this.tip.hidden = true;
  };

  Chart.prototype.showAt = function (t, withTip, py) {
    var g = this.geo, spec = this.spec;
    if (!g || t < spec.start || t > spec.end) { this.clear(); return; }
    this.hoverT = t; this.hoverTip = withTip;
    var x = g.xAt(t), cross = this.cross, tol = Math.max(this.step / 2, 1);
    cross.textContent = '';
    cross.setAttribute('visibility', 'visible');
    svg('line', {x1: x, x2: x, y1: g.y0, y2: g.y1, class: 'tchart-xline'}, cross);
    var rows = [], acc = 0, stack = spec.kind === 'stack';
    this.visible().forEach(function (s) {
      var i = nearest(s.points, t);
      if (i < 0 || Math.abs(s.points[i][0] - t) > tol) return;
      var v = s.points[i][1];
      acc += v;
      var y = g.yAt(stack ? acc : v);
      svg('circle', {cx: x, cy: y, r: 4, fill: s.color, class: 'tchart-dot'}, cross);
      rows.push({name: s.name, color: s.color, v: v});
    });
    if (!withTip) { this.tip.hidden = true; return; }

    var tip = this.tip;
    tip.textContent = '';
    html('div', 'tt-head', tip, stamp(t));
    // series order, as in the legend (this node first); a stack reads top-down
    if (stack) rows.reverse();
    rows.forEach(function (r) {
      var row = html('div', 'tt-row', tip);
      var sw = html('span', 'tchart-sw', row); sw.style.background = r.color;
      html('span', 'tt-name', row, r.name);
      html('span', 'tt-val', row, fmt(r.v, spec.unit));
    });
    if (stack && rows.length > 1) {
      var tot = html('div', 'tt-row tt-total', tip);
      html('span', '', tot); html('span', 'tt-name', tot, 'Total'); html('span', 'tt-val', tot, fmt(acc, spec.unit));
    }
    // events under the crosshair, the same ones folded: "×5 · 23:18–23:26"
    var groups = [], byLabel = {};
    this.events.forEach(function (e) {
      if (Math.abs(g.xAt(e.t) - x) > 6) return;
      var gr = byLabel[e.label];
      if (!gr) { gr = byLabel[e.label] = {e: e, n: 0, from: e.t, to: e.t}; groups.push(gr); }
      gr.n++; gr.from = Math.min(gr.from, e.t); gr.to = Math.max(gr.to, e.t);
    });
    groups.forEach(function (gr) {
      var row = html('div', 'tt-row tt-event', tip);
      var sw = html('span', 'tchart-sw', row); sw.style.background = gr.e.color;
      html('span', 'tt-name', row, gr.e.label);
      html('span', 'tt-val', row, (gr.n > 1 ? '×' + gr.n + ' · ' + hhmm(new Date(gr.from)) + '–' : '') + hhmm(new Date(gr.to)));
    });
    var note = (spec.notes || {})[String(t)];
    if (note) html('div', 'tt-note', tip, note);
    tip.hidden = false;
    // beside the crosshair, flipped to the left near the right edge
    var tw = tip.offsetWidth, th = tip.offsetHeight;
    var left = x + 14 + tw > g.W ? x - 14 - tw : x + 14;
    var top = Math.min(Math.max((py === undefined ? g.y0 : py) - th / 2, 0), Math.max(spec.height - th, 0));
    tip.style.left = Math.max(left, 0) + 'px';
    tip.style.top = top + 'px';
  };

  function init() {
    live = live.filter(function (c) {
      if (document.contains(c.fig)) return true;
      if (c.ro) c.ro.disconnect();
      return false;
    });
    document.querySelectorAll('figure.tchart:not(.tchart-ready)').forEach(function (fig) {
      try { live.push(new Chart(fig)); } catch (e) { console.error('chart', e); }
    });
    // a refresh under the pointer: show the hover again where it was
    if (pointer) live.forEach(function (c) {
      var r = c.plot.getBoundingClientRect();
      if (pointer.x >= r.left && pointer.x <= r.right && pointer.y >= r.top && pointer.y <= r.bottom)
        c.hover(pointer.x - r.left, pointer.y - r.top, false);
    });
  }

  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
  else init();
  // draw as soon as the new fragment is in, before the settle delay lets it paint empty
  document.addEventListener('htmx:afterSwap', init);
  document.addEventListener('htmx:afterSettle', init);
})();
