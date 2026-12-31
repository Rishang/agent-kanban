// The layout of the Graph view: pure functions without DOM code, so graph.test.mjs can run them in Node.
// Adapted from Kanvas 0.5.0 (https://github.com/XMihura/Kanvas), left to right only, with one row per lane.
//
// MIT License
//
// Copyright (c) 2026 XMihura
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in all
// copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
// SOFTWARE.
const GraphLayout = (() => {
  const CW = 240, CH = 110, STUB = 40; // a card's width and height; the height of the box a lane's finished tasks fold into
  const LEVEL = 70, GAP = 14, LANE_HEAD = 38, LANE_PAD = 14, LANE_GAP = 14;
  const SLOT = 16, SLOT_GAP = 6; // the room a long arrow takes in each depth it passes, and its spacing
  const PORT_GAP = 12, PORT_MARGIN = 16; // spacing of arrow ends along a card's side, and the corners they keep clear of
  const ARROW = 8; // arrows end this far from the card, so the tip touches it
  const FOLD_MIN = 3; // finished tasks in a lane before they fold
  const colX = d => LANE_PAD + d * (CW + LEVEL);

  // How many tasks each one comes after, along its longest chain. A loop is cut where it is met again.
  function chainDepths(deps) {
    const depth = new Map();
    for (const root of deps.keys()) {
      const stack = [[root, false]], onPath = new Set();
      while (stack.length) {
        const [k, expanded] = stack.pop();
        if (expanded) {
          onPath.delete(k);
          let best = 0;
          for (const d of deps.get(k)) if (depth.has(d)) best = Math.max(best, depth.get(d) + 1);
          depth.set(k, best);
        } else if (!depth.has(k) && !onPath.has(k)) {
          onPath.add(k);
          stack.push([k, true]);
          for (const d of deps.get(k)) if (!depth.has(d)) stack.push([d, false]);
        }
      }
    }
    return depth;
  }

  // Everything reachable from id: next maps an id to its neighbours.
  function reach(next, id) {
    const seen = new Set(), stack = [...(next.get(id) || [])];
    while (stack.length) {
      const x = stack.pop();
      if (seen.has(x)) continue;
      seen.add(x);
      stack.push(...(next.get(x) || []));
    }
    return seen;
  }

  // Links that another link of the same task already implies, as "dep>task" keys.
  function impliedEdges(deps) {
    const memo = new Map(), out = new Set();
    const up = k => { if (!memo.has(k)) memo.set(k, reach(deps, k)); return memo.get(k); };
    for (const [k, ds] of deps) if (ds.length > 1) for (const d of ds) if (ds.some(o => o !== d && up(o).has(d) && !up(d).has(o) && !up(o).has(k))) out.add(`${d}>${k}`);
    return out;
  }

  // Pairs i < j with a[i] > a[j].
  const inversions = a => a.reduce((n, x, i) => { for (let j = i + 1; j < a.length; j++) if (x > a[j]) n++; return n; }, 0);

  // The finished tasks of a lane with FOLD_MIN or more of them fold into one box, a stub. Lanes in open show them and keep
  // the stub, to fold them again; the task keep shows in any case. Returns the tasks to lay out and the stubs.
  function fold(tasks, open, keep) {
    const done = new Map(), gone = new Set(), stubs = [];
    for (const t of tasks) if (t.done) done.set(t.lane, [...(done.get(t.lane) || []), t.id]);
    for (const [lane, ids] of done) {
      if (ids.length < FOLD_MIN) continue;
      const shown = open.includes(lane);
      if (!shown) for (const id of ids) if (id !== keep) gone.add(id);
      stubs.push({ key: 'done:' + lane, lane, ids, open: shown });
    }
    return { tasks: tasks.filter(t => !gone.has(t.id)), stubs };
  }

  // Cubic Bézier from a to b as [start, control, control, end].
  function curve(a, b, gap = 0) {
    const d = Math.max(36, Math.abs(b.x - a.x) / 2);
    return [a, { x: a.x + d, y: a.y }, { x: b.x - d, y: b.y }, { x: b.x - gap, y: b.y }];
  }
  const path = segs => `M${segs[0][0].x},${segs[0][0].y}` + segs.map(([, p, q, b]) => ` C${p.x},${p.y} ${q.x},${q.y} ${b.x},${b.y}`).join('');

  // layout places tasks { id, lane, deps } in the rows of laneIds, left to right by depth. An arrow that skips depths gets a
  // thin slot in each one it passes, so it runs between cards and not under them. Implied arrows get no slots: the view
  // hides them unless one of their tasks is selected. stubs come from fold; each leads its lane's first cards.
  // Returns pos (a Map from id to { x, y }), lanes and stubs with their places, edges { from, to, implied, segs }, and the size.
  function layout(tasks, laneIds, stubs = []) {
    const vis = new Set(tasks.map(t => t.id));
    const deps = new Map(tasks.map(t => [t.id, t.deps.filter(d => vis.has(d))]));
    const depth = chainDepths(deps), implied = impliedEdges(deps), maxDepth = Math.max(0, ...depth.values());
    const lanes = laneIds.map(id => ({ id, cells: new Map() })), byLane = new Map(lanes.map(l => [l.id, l]));

    // Nodes are cards (task ids), stubs and slots ("dep>task@depth"). A cell holds a lane's nodes at one depth, top to bottom.
    const size = new Map(), laneOf = new Map(), depthOf = new Map(), up = new Map(), down = new Map();
    const node = (k, lane, d, s) => {
      size.set(k, s); laneOf.set(k, lane); depthOf.set(k, d); up.set(k, []); down.set(k, []);
      if (!lane.cells.has(d)) lane.cells.set(d, []);
      lane.cells.get(d).push(k);
    };
    for (const t of tasks) node(t.id, byLane.get(t.lane), depth.get(t.id), CH);
    for (const s of stubs) { const l = byLane.get(s.lane); node(s.key, l, l.cells.size ? Math.min(...l.cells.keys()) : 0, STUB); }

    const chains = [];
    for (const [to, ds] of deps) for (const from of ds) {
      if (implied.has(`${from}>${to}`)) continue;
      const via = [];
      for (let x = depth.get(from) + 1; x < depth.get(to); x++) { via.push(`${from}>${to}@${x}`); node(via.at(-1), laneOf.get(from), x, SLOT); }
      const all = [from, ...via, to];
      for (let i = 1; i < all.length; i++) { down.get(all[i - 1]).push(all[i]); up.get(all[i]).push(all[i - 1]); }
      chains.push({ from, to, via });
    }

    // at: a node's offset in its lane; center: its middle from the top of the graph.
    const at = new Map(), center = new Map();
    const gap = (a, b) => size.get(a) === SLOT || size.get(b) === SLOT ? SLOT_GAP : GAP;
    const place = () => {
      let top = 0;
      for (const l of lanes) {
        let extent = 0;
        for (const ids of l.cells.values()) for (const k of ids) {
          extent = Math.max(extent, at.get(k) + size.get(k));
          center.set(k, top + LANE_HEAD + at.get(k) + size.get(k) / 2);
        }
        l.top = top; l.height = LANE_HEAD + extent + LANE_PAD;
        top += l.height + LANE_GAP;
      }
      return Math.max(0, top - LANE_GAP);
    };
    const restack = () => {
      for (const l of lanes) for (const ids of l.cells.values()) {
        let o = 0;
        ids.forEach((k, i) => { if (i) o += gap(ids[i - 1], k); at.set(k, o); o += size.get(k); });
      }
      place();
    };
    restack();

    // Every arrow now spans one gap between depths, and two arrows in a gap cross exactly when their ends are in
    // opposite orders, so crossings are counted from ranks.
    const rank = new Map();
    const rankCell = (ids, li) => ids.forEach((k, i) => rank.set(k, li * 1e6 + i));
    const rankAll = () => lanes.forEach((l, li) => { for (const ids of l.cells.values()) rankCell(ids, li); });
    const nodesAt = Array.from({ length: maxDepth + 1 }, () => []);
    for (const [k, d] of depthOf) nodesAt[d].push(k);
    const ups = new Map(), downs = new Map(); // without the arrows that a loop turns back
    for (const [k, d] of depthOf) {
      ups.set(k, up.get(k).filter(n => depthOf.get(n) === d - 1));
      downs.set(k, down.get(k).filter(n => depthOf.get(n) === d + 1));
    }
    const crossings = () => {
      let c = 0;
      for (let d = 0; d < maxDepth; d++) {
        const segs = nodesAt[d].flatMap(k => downs.get(k).map(n => [rank.get(k), rank.get(n)]));
        c += inversions(segs.sort((a, b) => a[0] - b[0] || a[1] - b[1]).map(s => s[1]));
      }
      return c;
    };
    // Crossings between the arrows of u and those of v on one side, with u placed before v.
    const pairCrossings = (u, v, side) => {
      let c = 0;
      for (const a of side.get(u)) for (const b of side.get(v)) if (rank.get(a) > rank.get(b)) c++;
      return c;
    };
    // Crossings of the arrow through p (adjacent depths) with the other arrows.
    const pathCrossings = p => {
      let c = 0;
      for (let i = 1; i < p.length; i++) {
        const ra = rank.get(p[i - 1]), rb = rank.get(p[i]);
        for (const x of nodesAt[depthOf.get(p[i - 1])]) for (const y of downs.get(x)) if ((ra - rank.get(x)) * (rb - rank.get(y)) < 0) c++;
      }
      return c;
    };

    // Sweep over the depths, back and forth: order each cell by where its neighbours sit, and keep the best order.
    const mean = (k, ns) => ns.length ? ns.reduce((s, n) => s + center.get(n), 0) / ns.length : center.get(k);
    const snapshot = () => lanes.map(l => new Map([...l.cells].map(([d, ids]) => [d, [...ids]])));
    rankAll();
    let best = snapshot(), fewest = crossings();
    for (let pass = 0; pass < 8 && fewest; pass++) {
      const forward = pass % 2 === 0;
      for (let i = 0; i <= maxDepth; i++) {
        for (const l of lanes) {
          const ids = l.cells.get(forward ? i : maxDepth - i);
          if (!ids || ids.length < 2) continue;
          const score = new Map(ids.map(k => [k, mean(k, (forward ? up : down).get(k))]));
          ids.sort((a, b) => score.get(a) - score.get(b));
        }
        restack();
      }
      rankAll();
      const c = crossings();
      if (c < fewest) { best = snapshot(); fewest = c; }
    }
    lanes.forEach((l, i) => { l.cells = best[i]; });
    restack(); rankAll();

    // A long arrow between lanes starts in its first lane and moves to its last one in one gap: pick the gap where that
    // crosses the fewest arrows.
    const moveTo = (w, lane, index) => { // index: its place there, else beside its neighbours
      const d = depthOf.get(w), was = laneOf.get(w);
      if (was === lane) return;
      was.cells.get(d).splice(was.cells.get(d).indexOf(w), 1);
      if (!lane.cells.has(d)) lane.cells.set(d, []);
      const ids = lane.cells.get(d), target = mean(w, [...up.get(w), ...down.get(w)]), i = ids.findIndex(k => center.get(k) > target);
      ids.splice(index ?? (i < 0 ? ids.length : i), 0, w);
      laneOf.set(w, lane);
      rankCell(was.cells.get(d), lanes.indexOf(was)); rankCell(ids, lanes.indexOf(lane));
    };
    for (const { from, to, via } of chains) {
      const src = laneOf.get(from), dst = laneOf.get(to);
      if (src === dst || !via.length) continue;
      const all = [from, ...via, to];
      const places = via.map(w => src.cells.get(depthOf.get(w)).indexOf(w));
      let bestAt = via.length, c = pathCrossings(all), least = c;
      for (let s = via.length - 1; s >= 0; s--) { // one more slot in the last lane each time
        const beside = all.slice(s, s + 3), was = pathCrossings(beside); // only the gaps beside the slot change
        moveTo(via[s], dst);
        c += pathCrossings(beside) - was;
        if (c < least) { least = c; bestAt = s; }
      }
      for (let i = 0; i < bestAt; i++) moveTo(via[i], src, places[i]);
    }

    // Swap neighbours in a cell while that removes crossings.
    for (let round = 0, improved = true; improved && round < 8; round++) {
      improved = false;
      lanes.forEach((l, li) => {
        for (const ids of l.cells.values()) for (let i = 0; i + 1 < ids.length; i++) {
          const u = ids[i], v = ids[i + 1];
          if (pairCrossings(v, u, ups) + pairCrossings(v, u, downs) >= pairCrossings(u, v, ups) + pairCrossings(u, v, downs)) continue;
          ids[i] = v; ids[i + 1] = u;
          rankCell(ids, li);
          improved = true;
        }
      });
    }
    // Stubs have no arrows, so leading their cells changes no crossings.
    for (const s of stubs) {
      const l = laneOf.get(s.key), ids = l.cells.get(depthOf.get(s.key));
      ids.unshift(...ids.splice(ids.indexOf(s.key), 1));
      rankCell(ids, lanes.indexOf(l));
    }

    // Arrow ends spread along a card's side, in the order of the nodes at their other ends.
    const spread = (k, ns) => {
      const s = size.get(k) !== SLOT && ns.length > 1 ? Math.min(PORT_GAP, (CH - 2 * PORT_MARGIN) / (ns.length - 1)) : 0;
      return new Map([...ns].sort((a, b) => rank.get(a) - rank.get(b)).map((n, i) => [n, (i - (ns.length - 1) / 2) * s]));
    };
    const outOff = new Map(), inOff = new Map();
    for (const k of size.keys()) { outOff.set(k, spread(k, down.get(k))); inOff.set(k, spread(k, up.get(k))); }

    // Straight arrows (after Brandes and Köpf): in a lane, link each node to one neighbour at the depth beside it, without
    // links crossing. Linked nodes move as one chain, so the arrow between them is straight, and chains then stack as
    // tightly as their order allows. Done toward both sides; the one with more straight arrows wins.
    const align = forward => {
      const prev = new Map(), linked = new Set(), side = forward ? ups : downs;
      for (const l of lanes) for (let i = 1; i <= maxDepth; i++) {
        let last = -Infinity;
        for (const v of l.cells.get(forward ? i : maxDepth - i) || []) {
          const ns = side.get(v).filter(u => laneOf.get(u) === l).sort((a, b) => rank.get(a) - rank.get(b)), m = ns.length;
          const u = (m % 2 ? [ns[(m - 1) / 2]] : m ? [ns[m / 2 - 1], ns[m / 2]] : []).find(u => !linked.has(u) && rank.get(u) > last);
          if (u) { prev.set(v, u); linked.add(u); last = rank.get(u); }
        }
      }
      // Each node's offset from the first node of its chain.
      const root = new Map(), rel = new Map();
      const resolve = v => {
        if (root.has(v)) return;
        const u = prev.get(v);
        if (!u) { root.set(v, v); rel.set(v, 0); return; }
        resolve(u);
        const port = forward ? outOff.get(u).get(v) - inOff.get(v).get(u) : inOff.get(u).get(v) - outOff.get(v).get(u);
        root.set(v, root.get(u));
        rel.set(v, rel.get(u) + size.get(u) / 2 - size.get(v) / 2 + port);
      };
      for (const k of size.keys()) resolve(k);
      // Push chains apart until every cell keeps its order and spacing.
      const x = new Map([...root.values()].map(r => [r, 0]));
      for (let round = 0, moved = true; moved && round < size.size; round++) {
        moved = false;
        for (const l of lanes) for (const ids of l.cells.values()) for (let i = 1; i < ids.length; i++) {
          const a = ids[i - 1], b = ids[i], need = x.get(root.get(a)) + rel.get(a) + size.get(a) + gap(a, b) - rel.get(b);
          if (x.get(root.get(b)) < need) { x.set(root.get(b), need); moved = true; }
        }
      }
      return { links: prev.size, offset: k => x.get(root.get(k)) + rel.get(k) };
    };
    const back = align(false), forth = align(true), { offset } = forth.links > back.links ? forth : back;
    for (const l of lanes) {
      const ks = [...l.cells.values()].flat(), top = Math.min(...ks.map(offset));
      for (const k of ks) at.set(k, Math.round(offset(k) - top));
    }

    const height = place(), width = LANE_PAD * 2 + (maxDepth + 1) * CW + maxDepth * LEVEL;
    const pos = new Map(tasks.map(t => [t.id, { x: colX(depthOf.get(t.id)), y: center.get(t.id) - CH / 2 }]));
    const edges = chains.map(({ from, to, via }) => {
      let prev = { x: colX(depthOf.get(from)) + CW, y: center.get(from) + outOff.get(from).get(via[0] || to) };
      const segs = [];
      for (const w of via) {
        const x = colX(depthOf.get(w)), y = center.get(w), exit = { x: x + CW, y };
        segs.push(curve(prev, { x, y }), curve({ x, y }, exit));
        prev = exit;
      }
      segs.push(curve(prev, { x: colX(depthOf.get(to)), y: center.get(to) + inOff.get(to).get(via.at(-1) || from) }, ARROW));
      return { from, to, implied: false, segs };
    });
    for (const k of implied) {
      const [from, to] = k.split('>'), a = pos.get(from), b = pos.get(to);
      edges.push({ from, to, implied: true, segs: [curve({ x: a.x + CW, y: a.y + CH / 2 }, { x: b.x, y: b.y + CH / 2 }, ARROW)] });
    }
    return {
      pos, edges, width, height, deps,
      lanes: lanes.map(({ id, top, height }) => ({ id, top, height })),
      stubs: stubs.map(s => ({ ...s, x: colX(depthOf.get(s.key)), y: center.get(s.key) - STUB / 2 })),
    };
  }

  // The tasks that id waits for and those that wait for it, directly or through others, with id itself in both.
  function lineage(deps, id) {
    const kids = new Map();
    for (const [k, ds] of deps) for (const d of ds) kids.set(d, [...(kids.get(d) || []), k]);
    return { up: reach(deps, id).add(id), down: reach(kids, id).add(id) };
  }

  return { fold, layout, lineage, path, CW, CH, STUB };
})();
if (typeof module !== 'undefined') module.exports = GraphLayout;
