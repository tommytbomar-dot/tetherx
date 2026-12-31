/* TetherX v1.8.0 - Spatial 3D Command Deck Simulator (WebGL2 + Canvas2D fallback, 0 deps)
 * Strictly depicts simulated own-link 5G NR / Wi-Fi Direct telemetry only.
 */
(function () {
  "use strict";
  var root = document.getElementById("tx-live-demo");
  if (!root) return;

  var MODES = [
    ["lit", "Lit", "Lit \u2014 PBR + Fresnel Rim", "WebGL2 PBR", [0.22, 0.74, 0.97], [0.51, 0.55, 0.97], "#38bdf8", "#818cf8"],
    ["lumen", "Lumen GI", "Lumen GI \u2014 Indirect Bounce", "Bounce GI", [0.73, 0.9, 0.99], [0.22, 0.74, 0.97], "#bae6fd", "#38bdf8"],
    ["nanite", "Nanite", "Nanite \u2014 Cluster Wireframe", "Edge Mesh", [0.51, 0.55, 0.97], [0.75, 0.52, 0.99], "#818cf8", "#c084fc"],
    ["thermal", "Thermal", "Thermal \u2014 Headroom Forecast", "Thermal Map", [0.98, 0.75, 0.14], [0.96, 0.25, 0.37], "#fbbf24", "#f43f5e"],
    ["rffield", "RF Field", "RF Field \u2014 Own-Link Path Loss", "Path-Loss", [0.2, 0.83, 0.6], [0.22, 0.74, 0.97], "#34d399", "#38bdf8"],
    ["blueprint", "Blueprint", "Blueprint \u2014 CAD Orthographic", "Ortho CAD", [0.49, 0.83, 0.99], [0.22, 0.74, 0.97], "#7dd3fc", "#38bdf8"]
  ];

  var SCEN = [
    { l: "5G SA Turbo", b: "5G NR n77 (SA)", rs: "-82 dBm", si: "22 dB", ls: "3 dB", rt: "14 ms", j: "2.0 ms", th: "Nominal 36\u00b0C", r: "412 Mbps", p: "18.4 kpps",
      h: [.28, .22, .18, .16], sp: 1, cm: 0, rc: [.2, .83, .6], ra: .72, ue: [-2.1, .06, .35],
      nt: "USB + Pro bonding on n77 mid-band with Happy Eyeballs v2 dual-stack race.",
      nd: [["5G NR n77 \u2192 USB", "RSRP -82 dBm", "SINR 22 dB", "36\u00b0C Nominal", "Health 98%"],
           ["TX CORE v1.8.0", "RTT 14 ms", "Jitter 2.0 ms", "Mixed :8080/:8282", "DoH/DoT ON"],
           ["HOST PC (tetherx0)", "412 Mbps DL", "18.4 kpps", "MTU 1420 OK", "0 drops"],
           ["LAN PEER (WG:51820)", "5 GHz -48 dBm", "Loss 3 dB", "Idle Ready", "0 ms queue"]] },
    { l: "Dual-Phone Bonding", b: "5G NR + 5 GHz Direct", rs: "-85 dBm", si: "19 dB", ls: "4 dB", rt: "18 ms", j: "3.1 ms", th: "Cool 38\u00b0C", r: "548 Mbps", p: "24.2 kpps",
      h: [.36, .32, .24, .3], sp: 1.25, cm: 0, rc: [.22, .74, .97], ra: .85, ue: [-2.1, .06, .45],
      nt: "Smart bonding spreads flows across own primary 5G UE and secondary Wi-Fi Direct peer.",
      nd: [["Primary 5G UE", "RSRP -85 dBm", "SINR 19 dB", "38\u00b0C Cool", "62% flows"],
           ["TX CORE Bonder", "Mode: spread", "RTT 18 ms", "Jitter 3.1 ms", "Failover ON"],
           ["HOST PC Aggregated", "548 Mbps DL", "24.2 kpps", "Smooth QoS", "TLS 1.3 Pin"],
           ["Backup Phone UE", "5 GHz -48 dBm", "Loss 4 dB", "35\u00b0C Cool", "38% flows"]] },
    { l: "RF Floorplan Survey", b: "5G NR n77 / n41", rs: "-104 \u2192 -79 dBm", si: "8 \u2192 21 dB", ls: "14 \u2192 3 dB", rt: "16 ms", j: "2.2 ms", th: "Nominal 35\u00b0C", r: "365 Mbps", p: "15.1 kpps",
      h: [.46, .2, .16, .2], sp: .85, cm: 0, rc: [.98, .75, .14], ra: 1, ue: [-1.55, .28, -.55],
      nt: "Moving own UE to window sweet-spot lifts RSRP -104 to -79 dBm; excess loss drops 14 to 3 dB.",
      nd: [["Own UE Sweet-Spot", "RSRP -79 dBm", "Was -104 dBm", "SINR +13 dB", "Window best"],
           ["TX CORE Path-Loss", "Loss 3 dB", "Was 14 dB", "Own link only", "Local map"],
           ["HOST PC Desk", "5 GHz -45 dBm", "RTT 16 ms", "Jitter 2.2 ms", "365 Mbps"],
           ["LAN PEER Check", "5 GHz -52 dBm", "Loss 5 dB", "Direct LOS", "Local only"]] },
    { l: "TetherDrop Comet Burst", b: "5 GHz Wi-Fi Direct", rs: "-80 dBm", si: "23 dB", ls: "2 dB", rt: "9 ms", j: "1.1 ms", th: "Nominal 37\u00b0C", r: "890 Mbps P2P", p: "41.8 kpps",
      h: [.3, .42, .34, .38], sp: 2.35, cm: 1, rc: [.51, .55, .97], ra: .92, ue: [-2.05, .08, .2],
      nt: "Direct local TetherDrop P2P comet burst across own LAN with zero cloud hop.",
      nd: [["Sender 5G UE", "Wi-Fi -44 dBm", "Loss 2 dB", "0 cloud hops", "SHA-256 OK"],
           ["TX CORE Direct", "890 Mbps P2P", "41.8 kpps", "RTT 9 ms", "Comet ON"],
           ["HOST PC Target", "Jitter 1.1 ms", "Direct LAN", "4 MB chunk", "TLS 1.3 LAN"],
           ["LAN PEER Rx", "5 GHz -46 dBm", "Loss 2 dB", "Ready", "Drop OK"]] },
    { l: "Steam Deck Low-Jitter", b: "5 GHz + USB Relief", rs: "-83 dBm", si: "21 dB", ls: "3 dB", rt: "12 ms", j: "1.2 ms", th: "Warm 42\u00b0C shift", r: "198 Mbps", p: "14.6 kpps",
      h: [.84, .48, .26, .52], sp: 1.15, cm: 0, rc: [.96, .25, .37], ra: .8, ue: [-2.1, .06, .3],
      nt: "Warm 42\u00b0C headroom shifts load to USB/peer while Smooth QoS locks 1.2 ms jitter.",
      nd: [["5G UE (42\u00b0C Warm)", "Headroom Shift", "RSRP -83 dBm", "SINR 21 dB", "USB relief"],
           ["TX CORE Gaming", "RTT 12 ms", "Jitter 1.2 ms", "Smooth QoS", "HEv2 250ms"],
           ["HOST PC Gateway", "USB 70% share", "Temp 34\u00b0C", "MTU 1420", "Low queue"],
           ["Steam Deck Peer", "5 GHz -46 dBm", "Loss 3 dB", "Open NAT", "WG:51820"]] }
  ];

  var NODES = [
    { id: "5G UE", x: -2.1, y: .06, z: .35, k: "p" },
    { id: "TX CORE", x: 0, y: .16, z: 0, k: "c" },
    { id: "HOST PC", x: 2.1, y: -.02, z: .22, k: "h" },
    { id: "LAN PEER", x: .08, y: -.06, z: -1.78, k: "r" }
  ];
  var LINKS = [[0, 1, .88, .05], [1, 2, .88, 0], [0, 2, -.58, .65], [1, 3, .68, -.1]];

  function el(t, a, tx) {
    var e = document.createElement(t);
    if (a) for (var k in a) e.setAttribute(k, a[k]);
    if (tx != null) e.textContent = tx;
    return e;
  }

  var css = el("style");
  css.textContent =
    "#tx-live-demo .td-bar{display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap;margin-bottom:9px}" +
    "#tx-live-demo .td-row{display:flex;flex-wrap:wrap;gap:6px;align-items:center}" +
    "#tx-live-demo .td-sc{padding:5px 10px;border-radius:999px;border:1px solid var(--border);background:rgba(7,12,24,.9);color:var(--muted);font:600 12px inherit;cursor:pointer}" +
    "#tx-live-demo .td-sc[aria-pressed='true']{background:rgba(52,211,153,.16);color:#6ee7b7;border-color:rgba(52,211,153,.65)}" +
    "#tx-live-demo .td-bt{padding:6px 10px;border-radius:8px;border:1px solid rgba(56,189,248,.4);background:rgba(56,189,248,.12);color:#bae6fd;font:600 11.5px var(--mono);cursor:pointer}" +
    "#tx-live-demo .td-bt.pr{background:rgba(52,211,153,.2);border-color:rgba(52,211,153,.55);color:#ecfeff}" +
    "#tx-live-demo .td-bt.pl{background:rgba(129,140,248,.18);border-color:rgba(129,140,248,.58);color:#e0e7ff}" +
    "#tx-live-demo .td-vp{display:grid;grid-template-columns:1.5fr .92fr;gap:14px;padding:13px;border-radius:14px;border:1px solid rgba(56,189,248,.3);background:radial-gradient(circle at 50% 42%,#0c1b33,#040812 82%)}" +
    "#tx-live-demo .td-st{position:relative;width:100%;height:340px;border-radius:10px;overflow:hidden;background:#030711;border:1px solid rgba(148,163,184,.16);cursor:grab;touch-action:none}" +
    "#tx-live-demo .td-st:active{cursor:grabbing}#tx-live-demo canvas{width:100%;height:100%;display:block}" +
    "#tx-live-demo .td-su{position:absolute;top:9px;left:9px;padding:5px 8px;border-radius:7px;background:rgba(4,8,18,.8);border:1px solid rgba(52,211,153,.45);font:10.5px/1.36 var(--mono);color:#d1fae5;cursor:pointer}" +
    "#tx-live-demo .td-su b{color:#34d399;display:block}#tx-live-demo .td-lb{position:absolute;inset:0;pointer-events:none}" +
    "#tx-live-demo .td-tg{position:absolute;transform:translate(-50%,-50%);font:700 10px/1 var(--mono);padding:3px 6px;border-radius:5px;background:rgba(5,8,17,.75);border:1px solid rgba(56,189,248,.4);color:#e0f2fe;white-space:nowrap}" +
    "#tx-live-demo .td-tg.s{border-color:var(--ok);background:rgba(6,78,59,.8);color:#ecfdf5}" +
    "#tx-live-demo .td-ht{position:absolute;bottom:8px;right:9px;font:10px var(--mono);color:rgba(186,230,253,.72);background:rgba(5,8,17,.7);padding:2px 6px;border-radius:5px;pointer-events:none}" +
    "#tx-live-demo .td-sd{display:flex;flex-direction:column;justify-content:space-between;gap:9px}" +
    "#tx-live-demo .td-sd h3{margin:0 0 4px;font-size:17px}#tx-live-demo .td-sd p{margin:0;color:var(--muted);font-size:12.8px;line-height:1.42}" +
    "#tx-live-demo .td-gr{display:grid;grid-template-columns:1fr 1fr;gap:6px;font-family:var(--mono)}" +
    "#tx-live-demo .td-cl{padding:6px 8px;border-radius:8px;background:rgba(5,8,17,.72);border:1px solid var(--border)}" +
    "#tx-live-demo .td-cl span{display:block;font-size:9.5px;color:#64748b;text-transform:uppercase}#tx-live-demo .td-cl b{font-size:11.6px;color:var(--text)}" +
    "#tx-live-demo .td-in{padding:9px 10px;border-radius:10px;background:rgba(15,23,42,.82);border:1px solid rgba(56,189,248,.28)}" +
    "#tx-live-demo .td-ih{display:flex;align-items:center;justify-content:space-between;gap:5px;flex-wrap:wrap;margin-bottom:5px;font:700 11.5px var(--mono);color:#bae6fd}" +
    "#tx-live-demo .td-nb{padding:2px 5px;border-radius:5px;border:1px solid var(--border);background:#050a16;color:var(--muted);font:600 9.5px var(--mono);cursor:pointer}" +
    "#tx-live-demo .td-nb[aria-pressed='true']{border-color:var(--ok);color:#6ee7b7;background:rgba(52,211,153,.14)}" +
    "#tx-live-demo .td-ft{margin-top:9px;display:flex;justify-content:space-between;gap:8px;flex-wrap:wrap;font-size:11.5px;color:#93c5fd}" +
    "@media(max-width:820px){#tx-live-demo .td-vp{grid-template-columns:1fr}#tx-live-demo .td-st{height:265px}}";
  document.head.appendChild(css);

  root.innerHTML = "";
  var b1 = el("div", { class: "td-bar" }), mGrp = el("div", { class: "deck-modes", role: "group", "aria-label": "Shader modes" }), aGrp = el("div", { class: "td-row" });
  var pulseB = el("button", { type: "button", class: "td-bt pl" }, "Pulse Shockwave");
  var resetB = el("button", { type: "button", class: "td-bt" }, "Reset");
  var proofB = el("button", { type: "button", class: "td-bt pr" }, "Export Sample Proof PNG");
  aGrp.append(pulseB, resetB, proofB); b1.append(mGrp, aGrp);

  var b2 = el("div", { class: "td-bar" }), sGrp = el("div", { class: "td-row", role: "group", "aria-label": "Scenarios" });
  var engEl = el("span", { style: "font:11.5px var(--mono);color:var(--muted)" }, "Init...");
  b2.append(sGrp, engEl);

  var vp = el("div", { class: "td-vp" }), stage = el("div", { class: "td-st", tabindex: "0", "aria-label": "Interactive 3D TetherX command deck" });
  var cv = el("canvas", { id: "tx-deck-canvas" }), lbls = el("div", { class: "td-lb" }), statEl = el("div", { class: "td-su" });
  stage.append(cv, lbls, statEl, el("div", { class: "td-ht" }, "Drag orbit \u2022 Wheel/Pinch \u2022 Click node \u2022 [V] mode"));

  var side = el("div", { class: "td-sd" }), hw = el("div"), mT = el("h3"), mD = el("p"); hw.append(mT, mD);
  var mg = el("div", { class: "td-gr" }), mc = {};
  [["b", "Own Band"], ["rs", "RSRP"], ["si", "SINR / Loss"], ["rt", "RTT / Jitter"], ["r", "Throughput"], ["th", "Thermal"]].forEach(function (p) {
    var c = el("div", { class: "td-cl" }), b = el("b", null, "\u2014"); c.append(el("span", null, p[1]), b); mg.append(c); mc[p[0]] = b;
  });
  var insp = el("div", { class: "td-in" }), ih = el("div", { class: "td-ih" }), iT = el("b"), nRow = el("div", { class: "td-row" });
  ih.append(iT, nRow);
  var ig = el("div", { class: "td-gr" }), ic = [];
  for (var x = 0; x < 4; x++) { var cc = el("div", { class: "td-cl" }), bb = el("b", null, "\u2014"); cc.append(bb); ig.append(cc); ic.push(bb); }
  insp.append(ih, ig); side.append(hw, mg, insp); vp.append(stage, side);

  var ft = el("div", { class: "td-ft" });
  ft.append(el("span", null, "Simulated own-link 5G NR / Wi-Fi placement demo \u2014 zero tracking, runs locally in your browser."),
            el("span", { style: "font-family:var(--mono);color:var(--ok)" }, "0 CDN \u2022 Offline"));
  root.append(b1, b2, vp, ft);

  var mBs = MODES.map(function (m, i) { var b = el("button", { type: "button", class: "mode-btn", "aria-pressed": !i }, m[1]); b.onclick = function () { setM(i); }; mGrp.append(b); return b; });
  var sBs = SCEN.map(function (s, i) { var b = el("button", { type: "button", class: "td-sc", "aria-pressed": !i }, s.l); b.onclick = function () { setS(i); }; sGrp.append(b); return b; });
  var nTs = NODES.map(function (n) { var t = el("div", { class: "td-tg" }, n.id); lbls.append(t); return t; });
  var nBs = NODES.map(function (n, i) { var b = el("button", { type: "button", class: "td-nb", "aria-pressed": i === 1 }, n.id); b.onclick = function () { setN(i); }; nRow.append(b); return b; });

  var mi = 0, si = 0, ni = 1, showSt = 1, yaw = .36, pit = .4, dst = 6.6, tY = yaw, tP = pit, tD = dst;
  var ue = [-2.1, .06, .35], shAge = 99, shO = [0, 0], W = 600, H = 340, dpr = 1;
  var red = window.matchMedia && window.matchMedia("(prefers-reduced-motion:reduce)").matches;
  var inV = 1, isGL = 0, raf = 0, lT = 0, sT = 0, fps = 60, prj = [], gl = null, c2 = null;
  var PK = []; for (var i = 0; i < 52; i++) PK.push({ l: i % 4, t: i / 52, sp: .24 + (i % 5) * .045, d: i % 3 ? 1 : -1 });

  function ui() {
    var m = MODES[mi], s = SCEN[si];
    mT.textContent = m[2]; mD.textContent = s.nt;
    mc.b.textContent = s.b; mc.rs.textContent = s.rs; mc.si.textContent = s.si + " / " + s.ls;
    mc.rt.textContent = s.rt + " / " + s.j; mc.r.textContent = s.r; mc.th.textContent = s.th;
    mBs.forEach(function (b, k) { b.setAttribute("aria-pressed", k === mi); });
    sBs.forEach(function (b, k) { b.setAttribute("aria-pressed", k === si); });
    nBs.forEach(function (b, k) { b.setAttribute("aria-pressed", k === ni); });
    nTs.forEach(function (t, k) { t.classList.toggle("s", k === ni); });
    var nd = s.nd[ni]; iT.textContent = NODES[ni].id + " \u2022 " + nd[0];
    for (var k = 0; k < 4; k++) ic[k].textContent = nd[k + 1];
    engEl.textContent = (isGL ? "WebGL2" : "Canvas2D") + " \u00b7 " + m[3]; stTxt();
  }
  function stTxt() {
    var s = SCEN[si], m = MODES[mi];
    statEl.innerHTML = showSt ? "<b>" + (isGL ? "WEBGL2" : "CANVAS2D") + " \u2022 " + m[1].toUpperCase() + "</b>" +
      Math.round(fps) + " FPS (" + (1e3 / Math.max(10, fps)).toFixed(1) + " ms)<br>RTT " + s.rt + " \u2022 " + s.j + "<br>" + s.p : "<b>STAT [U]</b>";
  }
  function setM(k) { mi = (k + MODES.length) % MODES.length; ui(); go(); }
  function setS(k) { si = (k + SCEN.length) % SCEN.length; shO = [0, 0]; shAge = 0; ui(); go(); }
  function setN(k) { ni = (k + NODES.length) % NODES.length; shO = [ni ? NODES[ni].x : ue[0], ni ? NODES[ni].z : ue[2]]; shAge = 0; ui(); go(); }
  function pulse() { shO = [ni ? NODES[ni].x : ue[0], ni ? NODES[ni].z : ue[2]]; shAge = 0; go(); }
  function rst() { tY = .36; tP = .4; tD = 6.6; go(); }
  pulseB.onclick = pulse; resetB.onclick = rst; statEl.onclick = function () { showSt = !showSt; stTxt(); };

  /* Linear algebra */
  function mul(a, b) {
    var o = new Float32Array(16);
    for (var c = 0; c < 4; c++) for (var r = 0; r < 4; r++)
      o[c * 4 + r] = a[r] * b[c * 4] + a[4 + r] * b[c * 4 + 1] + a[8 + r] * b[c * 4 + 2] + a[12 + r] * b[c * 4 + 3];
    return o;
  }
  function persp(f, a, n, fr) { var t = 1 / Math.tan(f / 2), d = 1 / (n - fr); return new Float32Array([t / a, 0, 0, 0, 0, t, 0, 0, 0, 0, (fr + n) * d, -1, 0, 0, 2 * fr * n * d, 0]); }
  function ortho(w, h, n, f) { return new Float32Array([2 / w, 0, 0, 0, 0, 2 / h, 0, 0, 0, 0, -2 / (f - n), 0, 0, 0, -(f + n) / (f - n), 1]); }
  function look(e, g) {
    var zx = e[0] - g[0], zy = e[1] - g[1], zz = e[2] - g[2], l = Math.hypot(zx, zy, zz) || 1; zx /= l; zy /= l; zz /= l;
    var xx = zz, xz = -zx; l = Math.hypot(xx, xz) || 1; xx /= l; xz /= l;
    var yx = zy * xz, yy = zz * xx - zx * xz, yz = -zy * xx;
    return new Float32Array([xx, yx, zx, 0, 0, yy, zy, 0, xz, yz, zz, 0, -(xx * e[0] + xz * e[2]), -(yx * e[0] + yy * e[1] + yz * e[2]), -(zx * e[0] + zy * e[1] + zz * e[2]), 1]);
  }
  function trs(x, y, z, ry) { var c = Math.cos(ry), s = Math.sin(ry); return new Float32Array([c, 0, -s, 0, 0, 1, 0, 0, s, 0, c, 0, x, y, z, 1]); }
  function proj(M, x, y, z) {
    var cx = M[0] * x + M[4] * y + M[8] * z + M[12], cy = M[1] * x + M[5] * y + M[9] * z + M[13], cw = M[3] * x + M[7] * y + M[11] * z + M[15];
    return cw > .001 ? { x: (cx / cw * .5 + .5) * W, y: (.5 - cy / cw * .5) * H } : null;
  }
  function bez(lk, t) {
    var a = lk[0] ? [NODES[lk[0]].x, NODES[lk[0]].y, NODES[lk[0]].z] : ue, b = lk[1] ? [NODES[lk[1]].x, NODES[lk[1]].y, NODES[lk[1]].z] : ue;
    var y1 = Math.max(a[1], b[1]) + lk[2], u = 1 - t, u2 = u * u, t2 = t * t;
    var c1 = [a[0] * .65 + b[0] * .35, y1, a[2] * .65 + b[2] * .35 + lk[3]], c2 = [a[0] * .35 + b[0] * .65, y1, a[2] * .35 + b[2] * .65 + lk[3]];
    return [u2 * u * a[0] + 3 * u2 * t * c1[0] + 3 * u * t2 * c2[0] + t2 * t * b[0],
            u2 * u * a[1] + 3 * u2 * t * c1[1] + 3 * u * t2 * c2[1] + t2 * t * b[1],
            u2 * u * a[2] + 3 * u2 * t * c1[2] + 3 * u * t2 * c2[2] + t2 * t * b[2]];
  }

  /* Procedural hardware meshes */
  function geo(k) {
    var P = [], N = [], C = [], E = [];
    function tri(a, b, c, cr, cg, cb) {
      var ux = b[0] - a[0], uy = b[1] - a[1], uz = b[2] - a[2], vx = c[0] - a[0], vy = c[1] - a[1], vz = c[2] - a[2];
      var nx = uy * vz - uz * vy, ny = uz * vx - ux * vz, nz = ux * vy - uy * vx, l = Math.hypot(nx, ny, nz) || 1;
      [a, b, c].forEach(function (v) { P.push(v[0], v[1], v[2]); N.push(nx / l, ny / l, nz / l); C.push(cr, cg, cb); });
    }
    function ed(a, b) { E.push(a[0], a[1], a[2], b[0], b[1], b[2]); }
    function box(cx, cy, cz, sx, sy, sz, col, tx) {
      var hx = sx / 2, hy = sy / 2, hz = sz / 2, ct = Math.cos(tx || 0), st = Math.sin(tx || 0);
      function p(x, y, z) { return [cx + x, cy + y * ct - z * st, cz + y * st + z * ct]; }
      var v = [p(-hx, -hy, -hz), p(hx, -hy, -hz), p(hx, hy, -hz), p(-hx, hy, -hz), p(-hx, -hy, hz), p(hx, -hy, hz), p(hx, hy, hz), p(-hx, hy, hz)];
      [[4, 5, 6, 7], [1, 0, 3, 2], [5, 1, 2, 6], [0, 4, 7, 3], [7, 6, 2, 3], [0, 1, 5, 4]].forEach(function (f) { tri(v[f[0]], v[f[1]], v[f[2]], col[0], col[1], col[2]); tri(v[f[0]], v[f[2]], v[f[3]], col[0], col[1], col[2]); });
      [[0, 1], [1, 2], [2, 3], [3, 0], [4, 5], [5, 6], [6, 7], [7, 4], [0, 4], [1, 5], [2, 6], [3, 7]].forEach(function (e) { ed(v[e[0]], v[e[1]]); });
    }
    if (k === "p") {
      box(0, .08, 0, .56, .98, .085, [.1, .14, .24]); box(0, .09, .046, .48, .82, .015, [.14, .52, .82]); box(-.1, .34, -.05, .2, .24, .03, [.18, .24, .36]);
      for (var r = 0; r < 3; r++) for (var s = 0; s < 10; s++) {
        var p0 = r / 3 * Math.PI / 2, p1 = (r + 1) / 3 * Math.PI / 2, t0 = s / 10 * 6.283, t1 = (s + 1) / 10 * 6.283;
        function dp(ph, th) { return [Math.cos(ph) * Math.cos(th) * .22, .58 + Math.sin(ph) * .22, Math.cos(ph) * Math.sin(th) * .22]; }
        var a = dp(p0, t0), b = dp(p0, t1), c = dp(p1, t1), d = dp(p1, t0);
        tri(a, c, b, .22, .78, .98); if (r < 2) tri(a, d, c, .22, .78, .98); ed(a, b); ed(a, d);
      }
    } else if (k === "c") {
      var ring = [], top = [0, .74, 0], bot = [0, -.5, 0], rr = .68;
      for (var i = 0; i < 6; i++) ring.push([Math.cos(i * 1.0472) * .4, .12, Math.sin(i * 1.0472) * .4]);
      for (var j = 0; j < 6; j++) {
        var q0 = ring[j], q1 = ring[(j + 1) % 6], a0 = j * 1.0472, a1 = (j + 1) * 1.0472;
        tri(top, q1, q0, .38, .56, .98); tri(bot, q0, q1, .3, .45, .9); ed(top, q0); ed(bot, q0); ed(q0, q1);
        [.44, .12, -.2].forEach(function (yy) { ed([Math.cos(a0) * rr, yy, Math.sin(a0) * rr], [Math.cos(a1) * rr, yy, Math.sin(a1) * rr]); });
        ed([Math.cos(a0) * rr, -.2, Math.sin(a0) * rr], [Math.cos(a0) * rr, .44, Math.sin(a0) * rr]);
      }
      box(0, -.34, 0, .78, .08, .78, [.09, .13, .22]);
    } else if (k === "h") {
      box(0, -.22, .08, 1.06, .06, .66, [.16, .2, .3]); box(0, -.18, .12, .88, .015, .38, [.08, .11, .19]);
      box(0, .14, -.28, 1.06, .66, .045, [.13, .17, .27], -.24); box(0, .14, -.252, .94, .54, .014, [.15, .72, .64], -.24);
    } else {
      box(0, 0, 0, .88, .38, .11, [.13, .17, .26]); box(0, 0, .06, .52, .28, .015, [.22, .66, .95]);
      box(-.42, -.02, .02, .16, .44, .14, [.09, .12, .2]); box(.42, -.02, .02, .16, .44, .14, [.09, .12, .2]); box(.24, .28, 0, .04, .24, .04, [.5, .55, .98]);
    }
    return { P: P, N: N, C: C, E: E };
  }

  function shd(t, s) { var o = gl.createShader(t); gl.shaderSource(o, s); gl.compileShader(o); if (!gl.getShaderParameter(o, gl.COMPILE_STATUS)) throw new Error("shd"); return o; }
  function prg(v, f) { var p = gl.createProgram(); gl.attachShader(p, shd(gl.VERTEX_SHADER, v)); gl.attachShader(p, shd(gl.FRAGMENT_SHADER, f)); gl.linkProgram(p); if (!gl.getProgramParameter(p, gl.LINK_STATUS)) throw new Error("prg"); return p; }

  var MVS = "#version 300 es\nin vec3 aP,aN,aC;uniform mat4 uVP,uM;out vec3 vN,vW,vC;void main(){vec4 w=uM*vec4(aP,1.);vW=w.xyz;vN=mat3(uM)*aN;vC=aC;gl_Position=uVP*w;}";
  var MFS = "#version 300 es\nprecision highp float;in vec3 vN,vW,vC;uniform vec3 uE,uA,uS;uniform int uMd;uniform float uHt,uSl,uTm,uSk;uniform vec2 uU,uSO;out vec4 o;" +
    "void main(){vec3 N=normalize(vN),V=normalize(uE-vW),L=normalize(vec3(3.5,6.2,4.4));float df=max(dot(N,L),0.),sp=pow(max(dot(N,normalize(L+V)),0.),34.),fr=pow(1.-clamp(dot(N,V),0.,1.),2.6),bn=max(-N.y,0.)*.65+.18;" +
    "vec3 c=vC*(.28+df*.95)+sp*vec3(.7,.92,1.)*.55+fr*uA*(.62+uSl*.55)+bn*mix(uA,uS,.45)*.22;" +
    "if(uMd==1)c=mix(c,uA*(.45+bn*1.15)+uS*df*.4,.46);" +
    "else if(uMd==2){float cl=fract(sin(dot(floor(vW*9.),vec3(12.9,78.2,37.7)))*43758.);c=mix(vec3(.05,.08,.16),mix(uA,uS,cl),.42+fr*.5);}" +
    "else if(uMd==3){vec3 th=mix(vec3(.16,.34,.92),vec3(.98,.75,.14),clamp(uHt*1.3,0.,1.));th=mix(th,vec3(.96,.22,.36),clamp((uHt-.45)*1.8,0.,1.));c=th*(.4+df*.7)*(.86+.14*sin(vW.y*16.-uTm*3.2))+fr*th*.6;}" +
    "else if(uMd==4){float rw=.5+.5*sin(length(vW.xz-uU)*9.-uTm*4.);c=mix(c*.65,uA,rw*.55+fr*.55);}" +
    "else if(uMd==5)c=mix(vec3(.04,.15,.28),vec3(.45,.82,.98),df*.42+fr*.45);" +
    "float sw=smoothstep(.45,0.,abs(length(vW.xz-uSO)-uSk*3.8))*max(0.,1.-uSk*.65);" +
    "o=vec4(c+uA*sw*.85+vec3(.18,.86,.62)*uSl*fr*.45,1.);}";
  var FVS = "#version 300 es\nin vec3 aP;uniform mat4 uVP;out vec3 vW;void main(){vW=aP;gl_Position=uVP*vec4(aP,1.);}";
  var FFS = "#version 300 es\nprecision highp float;in vec3 vW;uniform float uTm,uRA,uSk;uniform int uMd;uniform vec3 uA,uS,uRC;uniform vec2 uU,uSO;out vec4 o;" +
    "void main(){float fd=smoothstep(7.2,1.2,length(vW.xz));vec2 g1=abs(fract(vW.xz-.5)-.5)/max(fwidth(vW.xz),vec2(1e-4)),g2=abs(fract(vW.xz*2.-.5)-.5)/max(fwidth(vW.xz*2.),vec2(1e-4));" +
    "float l1=1.-min(min(g1.x,g1.y),1.),l2=1.-min(min(g2.x,g2.y),1.);vec3 b=uMd==5?vec3(.03,.11,.22):vec3(.02,.04,.085);" +
    "float p0=exp(-dot(vW.xz-uU,vW.xz-uU)*.85),p1=exp(-dot(vW.xz,vW.xz)*.55),p2=exp(-dot(vW.xz-vec2(2.1,.22),vW.xz-vec2(2.1,.22))*.72),p3=exp(-dot(vW.xz-vec2(.08,-1.78),vW.xz-vec2(.08,-1.78))*.9);" +
    "b+=(uA*(p0*.26+p1*.24)+uS*p3*.24+vec3(.2,.83,.6)*p2*.2)*(uMd==1?1.85:1.);" +
    "float rU=length(vW.xz-uU),rg=pow(.5+.5*sin(rU*6.2-uTm*3.1),8.)*smoothstep(5.4,.2,rU);" +
    "b+=uRC*(rg*.55*uRA+exp(-rU*.42)*.22*uRA)*(uMd==4?1.7:(uMd==5?.2:.78));" +
    "float sw=smoothstep(.26,0.,abs(length(vW.xz-uSO)-uSk*3.8))*max(0.,1.-uSk*.6);" +
    "b+=mix(uA,vec3(.2,.9,.68),.35)*sw*1.1+(uMd==5?vec3(.32,.76,.98):uA)*(l1*.34+l2*.11)*(uMd==5?1.25:.85);" +
    "o=vec4(b*fd+vec3(.012,.025,.055)*(1.-fd),1.);}";
  var LVS = "#version 300 es\nin vec3 aP;uniform mat4 uVP,uM;void main(){gl_Position=uVP*uM*vec4(aP,1.);}";
  var LFS = "#version 300 es\nprecision highp float;uniform vec4 uC;out vec4 o;void main(){o=uC;}";
  var PVS = "#version 300 es\nin vec3 aP,aC;in float aS;uniform mat4 uVP;uniform float uD;out vec3 vC;void main(){vC=aC;vec4 p=uVP*vec4(aP,1.);gl_Position=p;gl_PointSize=clamp(aS*uD/max(1.,p.w*.26),2.5,28.);}";
  var PFS = "#version 300 es\nprecision highp float;in vec3 vC;out vec4 o;void main(){float a=pow(max(0.,1.-length(gl_PointCoord-.5)*2.),2.1);if(a<.02)discard;o=vec4(vC*1.25,a);}";

  var mP, fP, lP, pP, nV = [], fV, lB, ppB, psB, pcB, mU = {}, fU = {}, lU = {}, pU = {}, ID = new Float32Array([1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1]);
  function initGL() {
    var ctx = cv.getContext("webgl2", { antialias: true, preserveDrawingBuffer: true, powerPreference: "high-performance" });
    if (!ctx) return 0;
    gl = ctx; mP = prg(MVS, MFS); fP = prg(FVS, FFS); lP = prg(LVS, LFS); pP = prg(PVS, PFS);
    ["uVP", "uM", "uE", "uA", "uS", "uMd", "uHt", "uSl", "uTm", "uU", "uSO", "uSk"].forEach(function (k) { mU[k] = gl.getUniformLocation(mP, k); });
    ["uVP", "uTm", "uMd", "uA", "uS", "uRC", "uRA", "uU", "uSO", "uSk"].forEach(function (k) { fU[k] = gl.getUniformLocation(fP, k); });
    ["uVP", "uM", "uC"].forEach(function (k) { lU[k] = gl.getUniformLocation(lP, k); });
    ["uVP", "uD"].forEach(function (k) { pU[k] = gl.getUniformLocation(pP, k); });
    nV = NODES.map(function (n) {
      var g = geo(n.k), v = gl.createVertexArray(); gl.bindVertexArray(v);
      [["aP", g.P], ["aN", g.N], ["aC", g.C]].forEach(function (a) {
        var b = gl.createBuffer(); gl.bindBuffer(gl.ARRAY_BUFFER, b); gl.bufferData(gl.ARRAY_BUFFER, new Float32Array(a[1]), gl.STATIC_DRAW);
        var l = gl.getAttribLocation(mP, a[0]); gl.enableVertexAttribArray(l); gl.vertexAttribPointer(l, 3, gl.FLOAT, false, 0, 0);
      });
      var ev = gl.createVertexArray(); gl.bindVertexArray(ev);
      var eb = gl.createBuffer(); gl.bindBuffer(gl.ARRAY_BUFFER, eb); gl.bufferData(gl.ARRAY_BUFFER, new Float32Array(g.E), gl.STATIC_DRAW);
      var el = gl.getAttribLocation(lP, "aP"); gl.enableVertexAttribArray(el); gl.vertexAttribPointer(el, 3, gl.FLOAT, false, 0, 0);
      return { v: v, c: g.P.length / 3, e: ev, ec: g.E.length / 3 };
    });
    fV = gl.createVertexArray(); gl.bindVertexArray(fV);
    var fb = gl.createBuffer(); gl.bindBuffer(gl.ARRAY_BUFFER, fb);
    gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-7.5, -.78, -7.5, 7.5, -.78, -7.5, 7.5, -.78, 7.5, -7.5, -.78, -7.5, 7.5, -.78, 7.5, -7.5, -.78, 7.5]), gl.STATIC_DRAW);
    var fl = gl.getAttribLocation(fP, "aP"); gl.enableVertexAttribArray(fl); gl.vertexAttribPointer(fl, 3, gl.FLOAT, false, 0, 0);
    gl.bindVertexArray(null);
    lB = gl.createBuffer(); ppB = gl.createBuffer(); psB = gl.createBuffer(); pcB = gl.createBuffer();
    gl.enable(gl.DEPTH_TEST); gl.enable(gl.BLEND); gl.blendFunc(gl.SRC_ALPHA, gl.ONE_MINUS_SRC_ALPHA);
    return 1;
  }
  function swapTo2D() {
    var fresh = el("canvas"); fresh.className = cv.className; fresh.setAttribute("aria-label", cv.getAttribute("aria-label") || "");
    if (cv.parentNode) cv.parentNode.replaceChild(fresh, cv);
    cv = fresh; isGL = 0; gl = null; c2 = cv.getContext("2d");
  }
  try { isGL = initGL(); } catch (err) { swapTo2D(); }
  if (!isGL && !c2) c2 = cv.getContext("2d");
  cv.addEventListener("webglcontextlost", function (e) { e.preventDefault(); swapTo2D(); ui(); rsz(); go(); });

  function rsz() {
    var r = stage.getBoundingClientRect(); W = Math.max(240, r.width | 0); H = Math.max(200, r.height | 0);
    dpr = Math.min(window.devicePixelRatio || 1, 2); cv.width = (W * dpr) | 0; cv.height = (H * dpr) | 0;
    if (isGL && gl) gl.viewport(0, 0, cv.width, cv.height); else if (c2) c2.setTransform(dpr, 0, 0, dpr, 0, 0); go();
  }
  if (typeof ResizeObserver !== "undefined") new ResizeObserver(rsz).observe(stage); else window.addEventListener("resize", rsz);
  rsz();

  var pts = new Map(), d0 = null, lPn = 0, mv = 0;
  stage.addEventListener("pointerdown", function (e) { pts.set(e.pointerId, [e.clientX, e.clientY]); if (pts.size === 1) { d0 = 1; mv = 0; } if (stage.setPointerCapture) stage.setPointerCapture(e.pointerId); });
  stage.addEventListener("pointermove", function (e) {
    if (!pts.has(e.pointerId)) return; var pv = pts.get(e.pointerId); pts.set(e.pointerId, [e.clientX, e.clientY]);
    if (pts.size === 2) { var a = Array.from(pts.values()), d = Math.hypot(a[0][0] - a[1][0], a[0][1] - a[1][1]); if (lPn) tD = Math.max(3.6, Math.min(10.5, tD - (d - lPn) * .015)); lPn = d; mv = 99; go(); return; }
    var dx = e.clientX - pv[0], dy = e.clientY - pv[1]; mv += Math.hypot(dx, dy); tY += dx * .008; tP = Math.max(.08, Math.min(1.22, tP + dy * .006)); go();
  });
  function endP(e) {
    if (pts.size === 1 && d0 && mv < 7) {
      var r = stage.getBoundingClientRect(), cx = e.clientX - r.left, cy = e.clientY - r.top, bi = -1, bd = 48;
      prj.forEach(function (p, i) { if (p) { var dd = Math.hypot(p.x - cx, p.y - cy); if (dd < bd) { bd = dd; bi = i; } } });
      if (bi >= 0) setN(bi);
    }
    pts.delete(e.pointerId); if (pts.size < 2) lPn = 0;
  }
  stage.addEventListener("pointerup", endP); stage.addEventListener("pointercancel", endP);
  stage.addEventListener("wheel", function (e) { e.preventDefault(); tD = Math.max(3.6, Math.min(10.5, tD + e.deltaY * .004)); go(); }, { passive: false });
  document.addEventListener("keydown", function (e) {
    var tg = e.target && e.target.tagName; if (tg === "INPUT" || tg === "TEXTAREA" || tg === "SELECT") return;
    var k = e.key.toLowerCase();
    if (k === "v") setM(mi + 1); else if (k === "s") setS(si + 1); else if (k === "n") setN(ni + 1);
    else if (k === "p") pulse(); else if (k === "r") rst(); else if (k === "u") { showSt = !showSt; stTxt(); }
  });

  function drawGL(VP, eye, m, s) {
    gl.clearColor(mi === 5 ? .025 : .015, mi === 5 ? .095 : .028, mi === 5 ? .175 : .062, 1);
    gl.clear(gl.COLOR_BUFFER_BIT | gl.DEPTH_BUFFER_BIT);
    gl.useProgram(fP); gl.bindVertexArray(fV);
    gl.uniformMatrix4fv(fU.uVP, false, VP); gl.uniform1f(fU.uTm, sT); gl.uniform1i(fU.uMd, mi);
    gl.uniform3fv(fU.uA, m[4]); gl.uniform3fv(fU.uS, m[5]); gl.uniform3fv(fU.uRC, s.rc); gl.uniform1f(fU.uRA, s.ra);
    gl.uniform2f(fU.uU, ue[0], ue[2]); gl.uniform2f(fU.uSO, shO[0], shO[1]); gl.uniform1f(fU.uSk, shAge);
    gl.drawArrays(gl.TRIANGLES, 0, 6);

    var wS = mi === 2 || mi === 5; prj = [];
    for (var i = 0; i < 4; i++) {
      var nx = i ? NODES[i].x : ue[0], ny = (i ? NODES[i].y : ue[1]) + (red ? 0 : Math.sin(sT * 2 + i * 1.4) * .045), nz = i ? NODES[i].z : ue[2];
      var M = trs(nx, ny, nz, i === 1 ? sT * .45 : (i === 0 ? .4 : (i === 2 ? -.45 : .15)));
      gl.useProgram(mP); gl.bindVertexArray(nV[i].v);
      gl.uniformMatrix4fv(mU.uVP, false, VP); gl.uniformMatrix4fv(mU.uM, false, M); gl.uniform3fv(mU.uE, eye);
      gl.uniform3fv(mU.uA, m[4]); gl.uniform3fv(mU.uS, m[5]); gl.uniform1i(mU.uMd, mi); gl.uniform1f(mU.uHt, s.h[i]);
      gl.uniform1f(mU.uSl, i === ni ? 1 : 0); gl.uniform1f(mU.uTm, sT); gl.uniform2f(mU.uU, ue[0], ue[2]);
      gl.uniform2f(mU.uSO, shO[0], shO[1]); gl.uniform1f(mU.uSk, shAge);
      gl.drawArrays(gl.TRIANGLES, 0, nV[i].c);
      gl.useProgram(lP); gl.bindVertexArray(nV[i].e);
      gl.uniformMatrix4fv(lU.uVP, false, VP); gl.uniformMatrix4fv(lU.uM, false, M);
      var al = wS ? .92 : (i === ni ? .85 : .34);
      gl.uniform4f(lU.uC, i === ni ? .2 : m[4][0], i === ni ? .88 : m[4][1], i === ni ? .62 : m[4][2], al);
      gl.drawArrays(gl.LINES, 0, nV[i].ec);
      prj.push(proj(VP, nx, ny + .08, nz));
    }

    var sg = [], rg = [];
    for (var l = 0; l < 4; l++) for (var k = 0; k < 26; k++) { var a = bez(LINKS[l], k / 26), b = bez(LINKS[l], (k + 1) / 26); sg.push(a[0], a[1], a[2], b[0], b[1], b[2]); }
    for (var q = 0; q < 60; q++) { var a0 = q / 60 * 6.2832, a1 = (q + 1) / 60 * 6.2832; rg.push(Math.cos(a0) * 2.55, -.18, Math.sin(a0) * 2.05, Math.cos(a1) * 2.55, -.18, Math.sin(a1) * 2.05); }
    gl.useProgram(lP); gl.bindVertexArray(null); gl.bindBuffer(gl.ARRAY_BUFFER, lB);
    var ll = gl.getAttribLocation(lP, "aP"); gl.enableVertexAttribArray(ll); gl.vertexAttribPointer(ll, 3, gl.FLOAT, false, 0, 0);
    gl.uniformMatrix4fv(lU.uVP, false, VP); gl.uniformMatrix4fv(lU.uM, false, ID);
    gl.bufferData(gl.ARRAY_BUFFER, new Float32Array(sg), gl.DYNAMIC_DRAW);
    gl.uniform4f(lU.uC, m[4][0], m[4][1], m[4][2], wS ? .92 : .72); gl.drawArrays(gl.LINES, 0, sg.length / 3);
    gl.bufferData(gl.ARRAY_BUFFER, new Float32Array(rg), gl.DYNAMIC_DRAW);
    gl.uniform4f(lU.uC, m[5][0], m[5][1], m[5][2], .28); gl.drawArrays(gl.LINES, 0, rg.length / 3);

    var pP0 = [], pSz = [], pC0 = [], tl = s.cm ? 4 : 1;
    PK.forEach(function (pk) {
      for (var t = 0; t < tl; t++) {
        var pt = bez(LINKS[pk.l], (pk.t - pk.d * t * .022 + 1) % 1), fd = 1 - t / (tl + .3), cl = mi === 3 ? [1, .78, .22] : (pk.l % 2 ? m[5] : [.75, .95, 1]);
        pP0.push(pt[0], pt[1], pt[2]); pSz.push((s.cm ? 14 : 9.5) * fd); pC0.push(cl[0] * fd, cl[1] * fd, cl[2] * fd);
      }
    });
    gl.depthMask(false); gl.blendFunc(gl.SRC_ALPHA, gl.ONE); gl.useProgram(pP);
    gl.uniformMatrix4fv(pU.uVP, false, VP); gl.uniform1f(pU.uD, dpr);
    [[ppB, "aP", pP0, 3], [psB, "aS", pSz, 1], [pcB, "aC", pC0, 3]].forEach(function (a) {
      gl.bindBuffer(gl.ARRAY_BUFFER, a[0]); gl.bufferData(gl.ARRAY_BUFFER, new Float32Array(a[2]), gl.DYNAMIC_DRAW);
      var l = gl.getAttribLocation(pP, a[1]); gl.enableVertexAttribArray(l); gl.vertexAttribPointer(l, a[3], gl.FLOAT, false, 0, 0);
    });
    gl.drawArrays(gl.POINTS, 0, pSz.length);
    gl.disableVertexAttribArray(gl.getAttribLocation(pP, "aS")); gl.disableVertexAttribArray(gl.getAttribLocation(pP, "aC"));
    gl.blendFunc(gl.SRC_ALPHA, gl.ONE_MINUS_SRC_ALPHA); gl.depthMask(true);
  }

  function draw2D(VP, m, s) {
    if (!c2) return;
    c2.fillStyle = mi === 5 ? "#06182c" : "#040812"; c2.fillRect(0, 0, W, H);
    c2.strokeStyle = mi === 5 ? "rgba(125,211,252,.28)" : "rgba(56,189,248,.16)"; c2.lineWidth = 1;
    for (var g = -4; g <= 4; g++) {
      var a = proj(VP, g * .9, -.78, -3.6), b = proj(VP, g * .9, -.78, 3.6), c = proj(VP, -3.6, -.78, g * .9), d = proj(VP, 3.6, -.78, g * .9);
      if (a && b) { c2.beginPath(); c2.moveTo(a.x, a.y); c2.lineTo(b.x, b.y); c2.stroke(); }
      if (c && d) { c2.beginPath(); c2.moveTo(c.x, c.y); c2.lineTo(d.x, d.y); c2.stroke(); }
    }
    for (var rr = 0; rr < 3; rr++) {
      var rd = (sT * .9 + rr * 1.1) % 3.3;
      c2.strokeStyle = "rgba(" + ((s.rc[0] * 255) | 0) + "," + ((s.rc[1] * 255) | 0) + "," + ((s.rc[2] * 255) | 0) + "," + (.45 * (1 - rd / 3.4)).toFixed(2) + ")";
      c2.beginPath(); for (var k = 0; k <= 32; k++) { var p = proj(VP, ue[0] + Math.cos(k / 32 * 6.283) * rd, -.78, ue[2] + Math.sin(k / 32 * 6.283) * rd); if (p) k ? c2.lineTo(p.x, p.y) : c2.moveTo(p.x, p.y); } c2.stroke();
    }
    if (shAge < 1.8) {
      var sr = shAge * 3.8; c2.strokeStyle = "rgba(56,189,248," + Math.max(0, 1 - shAge * .58).toFixed(2) + ")"; c2.lineWidth = 2.2;
      c2.beginPath(); for (var q = 0; q <= 32; q++) { var sp = proj(VP, shO[0] + Math.cos(q / 32 * 6.283) * sr, -.76, shO[1] + Math.sin(q / 32 * 6.283) * sr); if (sp) q ? c2.lineTo(sp.x, sp.y) : c2.moveTo(sp.x, sp.y); } c2.stroke();
    }
    LINKS.forEach(function (lk, li) {
      c2.strokeStyle = li % 2 ? m[7] : m[6]; c2.lineWidth = 2; c2.beginPath();
      for (var i = 0; i <= 20; i++) { var pt = bez(lk, i / 20), pr = proj(VP, pt[0], pt[1], pt[2]); if (pr) i ? c2.lineTo(pr.x, pr.y) : c2.moveTo(pr.x, pr.y); } c2.stroke();
    });
    PK.forEach(function (pk) { var pt = bez(LINKS[pk.l], pk.t), pr = proj(VP, pt[0], pt[1], pt[2]); if (pr) { c2.fillStyle = s.cm ? "#e0f2fe" : m[6]; c2.beginPath(); c2.arc(pr.x, pr.y, s.cm ? 3.5 : 2.5, 0, 6.283); c2.fill(); } });
    prj = NODES.map(function (n, i) {
      var pr = proj(VP, i ? n.x : ue[0], i ? n.y : ue[1], i ? n.z : ue[2]);
      if (pr) {
        var rd = i === 1 ? 26 : 20; c2.fillStyle = mi === 3 ? "rgba(251,191,36,.32)" : "rgba(15,23,42,.92)"; c2.strokeStyle = i === ni ? "#34d399" : m[6]; c2.lineWidth = i === ni ? 3 : 2;
        c2.beginPath(); for (var s0 = 0; s0 < 6; s0++) { var vx = pr.x + Math.cos(s0 * 1.0472) * rd, vy = pr.y + Math.sin(s0 * 1.0472) * rd; s0 ? c2.lineTo(vx, vy) : c2.moveTo(vx, vy); } c2.closePath(); c2.fill(); c2.stroke();
      }
      return pr;
    });
  }

  function draw(ts) {
    raf = 0; var dt = lT ? Math.min(.05, (ts - lT) / 1e3) : .016; lT = ts; if (dt > 0) fps = fps * .9 + (1 / dt) * .1;
    var m = MODES[mi], s = SCEN[si];
    if (!red) { sT += dt; if (!pts.size) tY += dt * .11; PK.forEach(function (pk) { pk.t = (pk.t + pk.d * dt * pk.sp * s.sp + 1) % 1; }); }
    if (shAge < 2.2) shAge += dt * 1.45;
    yaw += (tY - yaw) * .14; pit += (tP - pit) * .14; dst += (tD - dst) * .14;
    for (var k = 0; k < 3; k++) ue[k] += (s.ue[k] - ue[k]) * .08;
    var eye = [Math.sin(yaw) * Math.cos(pit) * dst, Math.sin(pit) * dst + .25, Math.cos(yaw) * Math.cos(pit) * dst];
    var as = W / Math.max(1, H), VP = mul(mi === 5 ? ortho(6.8 * as, 6.8, .1, 30) : persp(.76, as, .2, 30), look(eye, [0, .02, -.15]));
    if (isGL && gl) drawGL(VP, eye, m, s); else draw2D(VP, m, s);
    prj.forEach(function (p, i) { if (!p) nTs[i].style.display = "none"; else { nTs[i].style.display = "block"; nTs[i].style.left = (p.x | 0) + "px"; nTs[i].style.top = ((p.y - (i === 1 ? 46 : 38)) | 0) + "px"; } });
    if (showSt && ((sT * 4) | 0) !== (((sT - dt) * 4) | 0)) stTxt();
    if ((!red && inV) || shAge < 2.1 || Math.abs(tY - yaw) > .002 || Math.abs(tD - dst) > .005) raf = window.requestAnimationFrame(draw);
  }
  function go() { if (!raf) { lT = 0; raf = window.requestAnimationFrame(draw); } }
  if (typeof IntersectionObserver !== "undefined") new IntersectionObserver(function (e) { inV = e[0].isIntersecting; if (inV) go(); }, { threshold: .05 }).observe(root);

  function rr(c, x, y, w, h, r) {
    c.beginPath(); if (c.roundRect) { c.roundRect(x, y, w, h, r); return; }
    c.moveTo(x + r, y); c.arcTo(x + w, y, x + w, y + h, r); c.arcTo(x + w, y + h, x, y + h, r); c.arcTo(x, y + h, x, y, r); c.arcTo(x, y, x + w, y, r); c.closePath();
  }
  proofB.onclick = function () {
    if (raf) { window.cancelAnimationFrame(raf); raf = 0; }
    var s = SCEN[si], m = MODES[mi]; draw(window.performance ? performance.now() : 0);
    var out = el("canvas"); out.width = 1200; out.height = 630; var c = out.getContext("2d");
    var g = c.createLinearGradient(0, 0, 1200, 630); g.addColorStop(0, "#050811"); g.addColorStop(.55, "#0a1428"); g.addColorStop(1, "#04101d");
    c.fillStyle = g; c.fillRect(0, 0, 1200, 630); c.strokeStyle = "rgba(56,189,248,.45)"; c.lineWidth = 2; c.strokeRect(20, 20, 1160, 590);
    c.save(); rr(c, 46, 132, 710, 398, 16); c.clip(); try { c.drawImage(cv, 46, 132, 710, 398); } catch (e) { c.fillStyle = "#081224"; c.fillRect(46, 132, 710, 398); } c.restore();
    c.strokeStyle = "rgba(56,189,248,.65)"; rr(c, 46, 132, 710, 398, 16); c.stroke();
    c.fillStyle = "#38bdf8"; c.font = "700 18px ui-monospace,Menlo,monospace"; c.fillText("TETHERX SPATIAL COMMAND DECK \u2022 PROOF STUDIO", 46, 68);
    c.fillStyle = "#f1f5f9"; c.font = "800 34px system-ui,-apple-system,sans-serif"; c.fillText(s.l, 46, 108);
    c.fillStyle = "#34d399"; c.font = "700 16px ui-monospace,Menlo,monospace"; c.textAlign = "right"; c.fillText("SHADER: " + m[1].toUpperCase(), 1154, 68); c.textAlign = "left";
    [["OWN LINK BAND", s.b], ["RSRP / SIGNAL", s.rs], ["SINR / EXCESS LOSS", s.si + " \u2022 " + s.ls], ["RTT / JITTER", s.rt + " \u2022 " + s.j], ["THERMAL HEADROOM", s.th], ["THROUGHPUT", s.r]].forEach(function (r, idx) {
      var y = 136 + idx * 65; c.fillStyle = "rgba(15,23,42,.88)"; c.strokeStyle = "rgba(148,163,184,.25)"; c.lineWidth = 1; rr(c, 784, y, 370, 54, 10); c.fill(); c.stroke();
      c.fillStyle = "#94a3b8"; c.font = "700 11px ui-monospace,Menlo,monospace"; c.fillText(r[0], 802, y + 20);
      c.fillStyle = "#f1f5f9"; c.font = "700 17px ui-monospace,Menlo,monospace"; c.fillText(r[1], 802, y + 43);
    });
    c.fillStyle = "#94a3b8"; c.font = "600 15px ui-monospace,Menlo,monospace"; c.fillText("TetherX v1.8.0 \u2022 Zero Telemetry \u2022 Simulator Sample", 46, 578);
    c.fillStyle = "#38bdf8"; c.textAlign = "right"; c.fillText("Own-Link Telemetry Only \u2022 Local Render", 1154, 578);
    function dl(h) { var a = el("a"); a.download = "tetherx-proof-card.png"; a.href = h; document.body.append(a); a.click(); a.remove(); if (h.indexOf("blob:") === 0) setTimeout(function () { URL.revokeObjectURL(h); }, 4e3); }
    if (out.toBlob) out.toBlob(function (bl) { if (bl) dl(URL.createObjectURL(bl)); }, "image/png"); else dl(out.toDataURL("image/png"));
    var o = proofB.textContent; proofB.textContent = "Saved PNG!"; setTimeout(function () { proofB.textContent = o; }, 1400);
  };

  ui(); go();
})();
