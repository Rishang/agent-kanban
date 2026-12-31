// Tests of the Graph view's layout: node --test web/graph.test.mjs
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
const { fold, layout, lineage, CW, CH, STUB } = createRequire(import.meta.url)('./graph.js');

// A made-up board: stories of about 8 tasks. A task waits for one or two earlier ones, mostly of its own story.
export function board(n, seed = 1) {
  const rnd = () => (seed = (seed * 48271) % 2147483647) / 2147483647, pick = a => a[Math.floor(rnd() * a.length)];
  const tasks = [], stories = Math.ceil(n / 8);
  for (let i = 0; i < n; i++) {
    const lane = 'S' + Math.floor(rnd() * stories), own = tasks.filter(t => t.lane === lane).slice(-4), deps = new Set();
    if (own.length && rnd() < .8) deps.add(pick(own).id);
    if (own.length && rnd() < .25) deps.add(pick(own).id);
    if (tasks.length && rnd() < .12) deps.add(pick(tasks.slice(-20)).id);
    tasks.push({ id: 'KB-' + (i + 1), lane, deps: [...deps], done: i < n / 4 });
  }
  return tasks;
}
const lanesOf = tasks => [...new Set(tasks.map(t => t.lane))];

function check(L, tasks) {
  const boxes = [...tasks.map(t => ({ id: t.id, lane: t.lane, ...L.pos.get(t.id), h: CH })), ...L.stubs.map(s => ({ id: s.key, lane: s.lane, x: s.x, y: s.y, h: STUB }))];
  for (const a of boxes) {
    assert.ok(Number.isFinite(a.x) && Number.isFinite(a.y), a.id + ' has no place');
    const l = L.lanes.find(l => l.id === a.lane);
    assert.ok(a.y >= l.top && a.y + a.h <= l.top + l.height && a.x >= 0 && a.x + CW <= L.width, a.id + ' is outside its lane');
    for (const b of boxes) if (a !== b) assert.ok(a.x + CW <= b.x || b.x + CW <= a.x || a.y + a.h <= b.y || b.y + b.h <= a.y, `${a.id} and ${b.id} overlap`);
  }
  // Drawn arrows go from the right side of a card to just before the left side of another, and never under a box.
  for (const e of L.edges) {
    const a = L.pos.get(e.from), b = L.pos.get(e.to), start = e.segs[0][0], end = e.segs.at(-1)[3], name = `${e.from} > ${e.to}`;
    if (e.implied || a.x >= b.x) continue; // hidden, or turned back by a loop
    assert.ok(start.x === a.x + CW && start.y > a.y && start.y < a.y + CH, name + ' starts off its card');
    assert.ok(end.x === b.x - 8 && end.y > b.y && end.y < b.y + CH, name + ' ends off its card');
    for (const [p, , , q] of e.segs) for (const o of boxes) if (o.id !== e.from && o.id !== e.to && p.x < o.x + CW && q.x > o.x) {
      assert.ok(p.y === q.y && (p.y <= o.y || p.y >= o.y + o.h), `${name} runs under ${o.id}`);
    }
  }
  L.lanes.forEach((l, i) => assert.ok(!i || l.top >= L.lanes[i - 1].top + L.lanes[i - 1].height, 'lanes overlap'));
}

for (const n of [15, 60, 300]) test(`${n} tasks: every card has a place, none overlap, arrows point right`, () => {
  for (let seed = 1; seed <= (n < 300 ? 20 : 3); seed++) {
    const all = board(n, seed), { tasks, stubs } = fold(all, [], null), L = layout(tasks, lanesOf(all), stubs);
    check(L, tasks);
    for (const e of L.edges) assert.ok(L.pos.get(e.from).x < L.pos.get(e.to).x, `${e.from} > ${e.to} points left`);
    assert.equal(L.edges.length, tasks.reduce((s, t) => s + L.deps.get(t.id).length, 0));
  }
});

test('a loop made outside the board still gets a layout', () => {
  const tasks = [['A', 'C'], ['B', 'A'], ['C', 'B'], ['D', 'D'], ['E', 'C', 'A', 'B']].map(([id, ...deps]) => ({ id, lane: 'x', deps }));
  const L = layout(tasks, ['x']);
  check(L, tasks);
  assert.equal(L.edges.length, 7);
  assert.deepEqual([...lineage(L.deps, 'A').up].sort(), ['A', 'B', 'C']);
  // The loop K > O > K must not hide that K also waits for A.
  const K = layout([['A'], ['K', 'O', 'A'], ['O', 'K']].map(([id, ...deps]) => ({ id, lane: 'x', deps })), ['x']);
  assert.ok(!K.edges.some(e => e.implied));
});

test('a link that others imply is marked, and lineage follows links both ways', () => {
  const tasks = [['A'], ['B', 'A'], ['C', 'B', 'A'], ['D', 'C'], ['E', 'A', 'gone']].map(([id, ...deps]) => ({ id, lane: 'x', deps }));
  const L = layout(tasks, ['x']);
  assert.deepEqual(L.edges.filter(e => e.implied).map(e => e.from + e.to), ['AC']);
  const { up, down } = lineage(L.deps, 'B');
  assert.deepEqual([[...up].sort(), [...down].sort()], [['A', 'B'], ['B', 'C', 'D']]);
});

test('three finished tasks in a lane fold; an open lane and the open task show', () => {
  const tasks = ['A', 'B', 'C', 'D', 'E', 'F'].map((id, i) => ({ id, lane: i < 4 ? 'x' : 'y', deps: [], done: id !== 'D' }));
  const ids = r => r.tasks.map(t => t.id).join('');
  assert.equal(ids(fold(tasks, [], null)), 'DEF');
  assert.equal(ids(fold(tasks, [], 'B')), 'BDEF');
  const open = fold(tasks, ['x'], null);
  assert.equal(ids(open), 'ABCDEF');
  assert.deepEqual(open.stubs, [{ key: 'done:x', lane: 'x', ids: ['A', 'B', 'C'], open: true }]);
  const only = tasks.slice(0, 3), all = fold(only, [], null); // nothing left but the box
  check(layout(all.tasks, ['x'], all.stubs), all.tasks);
});

test('trying the gaps of a long arrow leaves no crossing behind', () => {
  const tasks = [['T0', 'b'], ['T1', 'a', 'T0'], ['T2', 'b', 'T1'], ['T3', 'b', 'T0'], ['T4', 'a', 'T2'], ['T5', 'a', 'T2', 'T3']]
    .map(([id, lane, ...deps]) => ({ id, lane, deps }));
  const L = layout(tasks, ['a', 'b']), parts = L.edges.filter(e => !e.implied).flatMap(e => e.segs.map(([p, , , q]) => ({ x: p.x, a: p.y, b: q.y })));
  for (const p of parts) for (const q of parts) assert.ok(p.x !== q.x || (p.a - q.a) * (p.b - q.b) >= 0, 'two arrows cross');
});

test('an empty graph', () => assert.equal(layout([], []).height, 0));
