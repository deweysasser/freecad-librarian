// The library page. It uses only the API that openapi.yaml describes. Every name, tag and message comes from
// somebody's files, so it goes into the page as text, never as HTML.
import {Viewer, parseMesh} from './viewer.js';

const $ = id => document.getElementById(id);

// el makes an element. Children that are null, false or '' are left out; strings become text.
function el(tag, props = {}, ...children) {
  const {data = {}, ...rest} = props, e = Object.assign(document.createElement(tag), rest);
  Object.assign(e.dataset, data);
  e.append(...children.filter(Boolean));
  return e;
}
// visible shows what a name could disguise itself with: control characters, and those that turn or hide text.
const visible = text => text.replace(/[\p{Cc}\u00ad\u061c\u180e\u200b\u200e\u200f\u2028-\u202e\u2060-\u206f\ufeff]/gu,
  c => `⟨U+${c.codePointAt(0).toString(16).toUpperCase().padStart(4, '0')}⟩`);
// named is a name within other text. In a bdi, letters written from right to left can't move what is around them.
const named = text => el('bdi', {}, visible(text));
// dotted puts dots between those parts that are there.
const dotted = parts => parts.filter(Boolean).flatMap((p, i) => i ? [' · ', p] : [p]);
const button = (label, onclick, props = {}) => el('button', {type: 'button', onclick, ...props}, ...[label].flat());

const plural = (n, word) => `${n}\u00a0${word}${n === 1 ? '' : 's'}`;
const day = time => new Date(time).toLocaleDateString('sv'); // 2026-12-26
const size = bytes => bytes < 1e5 ? `${Math.ceil(bytes / 1e3)} kB` : `${(bytes / 1e6).toFixed(1)} MB`;
const base = path => path.slice(path.lastIndexOf('/') + 1);
const folderOf = path => path.includes('/') ? path.slice(0, path.lastIndexOf('/')) : '.';
const folderName = folder => folder === '.' ? '(top level)' : visible(folder);
// A file called just "v2" gives a design no name, and other names have nothing that can be seen.
const blank = text => !/[\p{L}\p{N}\p{P}\p{S}]/u.test(text.replace(/[\u115f\u1160\u2800\u3164\uffa0]/g, ''));
const nameOf = d => visible([d.name, d.folder === '.' ? '' : base(d.folder), base(d.current.path)].find(n => !blank(n)) ?? '(no name)');
const sentence = text => text.charAt(0).toUpperCase() + text.slice(1) + (/[.!?]$/.test(text) ? '' : '.');

// ---- The API ----

class Refused extends Error {
  constructor(status, code, message, there) { super(sentence(message)); Object.assign(this, {status, code, there}); }
}
const gone = () => new Refused(0, 'offline', 'The server can’t be reached.');

function refusal(status, text) {
  try {
    const {error, message, there} = JSON.parse(text);
    return new Refused(status, error, message, there);
  } catch { return new Refused(status, 'unknown', `The server can’t do this now (${status}). Try again.`); }
}

async function api(path, options) {
  const r = await fetch('/api/v1/' + path, options).catch(e => { throw e.name === 'AbortError' ? e : gone(); });
  if (!r.ok) throw refusal(r.status, await r.text());
  return r;
}
const get = async path => (await api(path)).json();

// all collects a list from all its pages.
async function all(path, name) {
  const list = [];
  let next = '';
  do {
    const page = await get(`${path}${path.includes('?') ? '&' : '?'}limit=500&cursor=${next}`);
    list.push(...page[name]);
    next = page.next;
  } while (next);
  return list;
}

// ---- Telling the person ----

let noteTimer;
// tell shows a message over whatever is open. An error stays until the next message, or a click.
function tell(message, error = false, ...more) { // message can be a list of texts and elements
  const note = $('note'), open = [...document.querySelectorAll('dialog[open]')].pop();
  (open || document.body).append(note);
  note.hidden = false;
  note.replaceChildren(el('span', {className: 'f'}, ...[message].flat()), ...more.filter(Boolean), button('OK', () => { note.hidden = true; }));
  clearTimeout(noteTimer);
  if (!error) noteTimer = setTimeout(() => { note.hidden = true; }, 6000);
}

// It opens another tab, so that nothing here is lost.
const signInAgain = () => el('a', {href: '/login?next=/', target: '_blank', rel: 'noopener'}, 'Sign in again');

const tellSignedOut = () => tell('You are signed out.', true, signInAgain());

function failed(e) {
  if (e.name === 'AbortError') return;
  if (e.status === 401) { signedOut(); tellSignedOut(); }
  else if (e instanceof Refused) tell(e.message, true);
  else { console.error(e); tell('Something went wrong in this page. Reload it.', true); }
}
// doing runs what a person asked for, and tells them if it fails.
const doing = action => (...args) => action(...args).catch(failed);

let me = null, out = false, offline = false;

function banner() {
  const line = (text, className = 'w') => text && el('p', {className}, text);
  const lines = [
    offline && line('The server can’t be reached. Trying again.'),
    out && me && el('p', {className: 'w'}, 'You are signed out, and this list is no longer kept up to date. ', signInAgain()),
    line(me?.problem), line(me?.server_problem),
    me?.local && line(`Local mode: nobody has to sign in, and everybody who uses this computer is “${visible(me.name)}”.`, 'd'),
  ].filter(Boolean);
  const text = lines.map(l => l.textContent).join('\n');
  if ($('banner').dataset.text === text) return; // or it would be read out again
  $('banner').dataset.text = text;
  $('banner').replaceChildren(...lines);
}

function signedOut() {
  out = true;
  stream?.close();
  if (!me) {
    $('none').replaceChildren(el('p', {}, 'Sign in to see your designs.'),
      el('a', {className: 'button main', href: '/login?next=' + encodeURIComponent(location.pathname + location.search)}, 'Sign in'));
  }
  banner();
}

async function whoami() {
  const now = await get('me');
  if (me && me.folder !== now.folder) location.reload(); // somebody else has signed in
  me = now;
  out = offline = false;
  banner();
  $('controls').hidden = $('index').hidden = false;
  $('open-account').textContent = visible(me.name);
  $('open-upload').hidden = me.read_only;
}

// ---- The address: what is shown, so that it can be kept as a bookmark ----

function view() {
  const p = new URLSearchParams(location.search);
  return {q: p.get('q') || '', tags: p.getAll('tag'), folder: p.get('folder') || '', scope: p.get('scope') === 'shared' ? 'shared' : 'mine',
    sort: p.get('sort') === 'name' ? 'name' : 'recent', design: p.get('design') || '', deleted: p.get('deleted') === '1', groups: p.get('view') === 'groups'};
}

function filterOf(v) {
  const p = new URLSearchParams();
  if (v.q) p.set('q', v.q);
  for (const tag of v.tags) p.append('tag', tag);
  if (v.folder) p.set('folder', v.folder);
  if (v.scope !== 'mine') p.set('scope', v.scope);
  if (v.sort !== 'recent') p.set('sort', v.sort);
  if (v.deleted) p.set('deleted', '1');
  return p;
}

let typing = 0;   // a timer, while what is typed is not in the address yet
let leaving = null; // what to do once the history has gone back, which takes a moment

// go changes what is shown. The state says how the entry in the history came about.
function go(change, state = {}, replace = false) {
  if (leaving) { leaving.push(() => go(change, state, replace)); return; }
  if (typing) typed(); // so that going back leads to it
  const v = {...view(), q: $('q').value.trim(), ...change}, p = filterOf(v);
  if (v.groups) p.set('view', 'groups');
  if (v.design) p.set('design', v.design);
  const address = '/' + (p.size ? '?' + p : '');
  if (address === location.pathname + location.search) return;
  history[replace ? 'replaceState' : 'pushState'](state, '', address);
  if (!v.design && !('design' in change)) scrollTo(0, 0);
  route();
}

function route() {
  const v = view();
  if ($('q').value.trim() !== v.q) $('q').value = v.q;
  $('sort').value = v.sort;
  $('deleted').checked = v.deleted;
  if (!me) return;
  drawIndex();
  drawGroups();
  if (list.filter !== filterOf(v).toString()) doing(load)();
  if (index.scope !== v.scope || index.deleted !== v.deleted) doing(loadIndex)();
  if (v.design !== shown?.id) v.design ? doing(openDesign)(v.design) : $('design').close();
  else if (shown?.d) drawDesign(); // what is deleted may be shown now, or no longer
}
addEventListener('popstate', () => {
  const then = leaving || [];
  leaving = null;
  route();
  for (const go of then) go();
});

// ---- Lists ----

// keep brings the children of a box in step with items, which each have an id. It touches only what has changed, so
// that the scroll position, the focus and opened parts stay. An element is used again for an equal item, with what its
// buttons do, so an item must have everything that this depends on, such as the ID of its design.
const kept = new WeakMap();
function keep(box, items, make) {
  const old = kept.get(box) || new Map(), now = new Map(), focus = document.activeElement, within = box.contains(focus);
  const id = within && focus.closest('[data-id]')?.dataset.id, at = [...old.keys()].indexOf(id);
  for (const item of items) {
    const text = JSON.stringify(item);
    let k = old.get(item.id);
    if (k?.text !== text) {
      const node = make(item);
      node.dataset.id = item.id;
      if (k) {
        for (const d of k.node.querySelectorAll('details[open]')) {
          const same = node.querySelector(`details[data-part="${CSS.escape(d.dataset.part)}"]`);
          if (same) same.open = true;
        }
        k.node.replaceWith(node);
      }
      k = {text, node};
    }
    now.set(item.id, k);
  }
  for (const [id, k] of old) if (!now.has(id)) k.node.remove();
  let next = box.firstChild;
  for (const {node} of now.values()) {
    if (node === next) next = next.nextSibling;
    else box.insertBefore(node, next);
  }
  kept.set(box, now);
  if (within && document.activeElement !== focus) {
    // What had the focus is made anew, or gone. Then its neighbour gets it, or what the box names for that.
    const node = (now.get(id) || [...now.values()][Math.min(at, now.size - 1)])?.node, next = $(box.dataset.next);
    const part = node?.querySelector(`[data-part="${CSS.escape(focus.dataset.part || '')}"]`);
    (box.contains(focus) ? focus : part || (next?.offsetParent ? next : node))?.focus({preventScroll: true});
  }
}

// ---- Pictures ----

const stateText = {waiting: 'Waiting for its 3D view', running: 'Making its 3D view…', empty: 'Nothing to show: only sketches', failed: 'No 3D view'};

// A thumbnail can change while its file stays, when a part it links to does. Then the server names another preview.
const thumbnail = f => `/api/v1/files/${f.id}/thumbnail?preview=${f.conversion.preview}`;

// picture gives what fills a design's square: its thumbnail, or why there is none.
function picture(f, alt) {
  const {status, reason} = f.conversion;
  if (status === 'ready') return el('img', {loading: 'lazy', alt, src: thumbnail(f)});
  return el('span', {}, stateText[status], status === 'failed' && reason && el('br'), status === 'failed' && reason);
}

// ---- The cards ----

const pageSize = 100;
let list = {filter: null, designs: [], total: 0, next: ''}, listTurn = 0, loading = 0, loadingMore = false; // loading is the turn that runs

const designsAt = (filter, limit, cursor) => get(`designs?${filter}${filter.includes('scope=') ? '' : '&scope=mine'}&limit=${limit}&cursor=${cursor}`);

// load gets the list for the address, and as many designs as were there before if that is the same list.
async function load() {
  const turn = ++listTurn, filter = filterOf(view()).toString();
  const want = filter === list.filter ? Math.max(pageSize, list.designs.length) : pageSize;
  const now = {filter, designs: [], next: ''};
  loading = turn;
  try {
    do {
      const page = await designsAt(filter, Math.min(500, want - now.designs.length), now.next);
      if (turn !== listTurn) return;
      now.designs.push(...page.designs);
      now.total = page.total;
      now.next = page.next;
    } while (now.next && now.designs.length < want);
  } finally { if (loading === turn) loading = 0; }
  list = now;
  drawCards();
}

async function loadMore() {
  const at = list;
  if (!at.next || loading || loadingMore || out) return;
  loadingMore = true;
  try {
    const page = await designsAt(at.filter, pageSize, at.next);
    if (at !== list || loading) {
      watchEnd(); // the new list may have come to its end already, while this ran
      return;
    }
    const have = new Set(at.designs.map(d => d.id));
    at.designs.push(...page.designs.filter(d => !have.has(d.id)));
    at.next = page.next;
  } finally { loadingMore = false; }
  drawCards();
}

// It says so only when the end comes near, so it is asked again after each change of the list.
const nearEnd = new IntersectionObserver(([e]) => { if (e.isIntersecting) doing(loadMore)(); }, {rootMargin: '1200px'});

function watchEnd() {
  nearEnd.unobserve($('more'));
  if (list.next) nearEnd.observe($('more'));
}

function drawCards() {
  const {designs, total} = list, v = view(), filtered = v.q || v.tags.length || v.folder;
  if (!v.groups) $('count').textContent = plural(total, 'design');
  for (const d of designs) known.set(d.id, d);
  keep($('cards'), designs, card);
  drawHeading();
  drawSelection();
  watchEnd();
  if (total) $('none').replaceChildren();
  else if (filtered) $('none').replaceChildren('No design matches.', button('Show all', () => { $('q').value = ''; go({q: '', tags: [], folder: ''}); }));
  else if (v.scope === 'shared') $('none').replaceChildren('Nobody shares a design with you.');
  else $('none').replaceChildren('You have no designs yet. Files that arrive in your folder show up here by themselves.');
}

// goneOn is the day a deleted file leaves the folder for good.
const keepDeleted = 30 * 864e5;
const goneOn = deleted => day(new Date(deleted).getTime() + keepDeleted);
const deletedLabel = f => el('span', {className: 'del', title: 'It is still in your folder until then. Only you see it.'}, `Deleted · gone for good on ${goneOn(f.deleted)}`);

function card(d) {
  const f = d.current, about = [f.version, day(d.modified), d.versions > 1 && plural(d.versions, 'version'), d.exports > 0 && plural(d.exports, 'export'), !d.mine && el('span', {}, 'by ', named(d.owner))];
  // A click ticks a design of the person's own, and a double click opens it, as does Enter. What can't be ticked opens at once.
  const can = d.mine && !me.read_only, open = () => go({design: d.id}, {opened: true});
  const toggle = () => { picked.has(d.id) ? picked.delete(d.id) : picked.add(d.id); drawSelection(); };
  const pick = can && el('input', {type: 'checkbox', className: 'pick', tabIndex: -1, ariaLabel: 'Tick ' + nameOf(d),
    onclick: e => e.stopPropagation(), ondblclick: e => e.stopPropagation(), onchange: toggle});
  return el('a', {className: d.deleted ? 'c gone' : 'c', title: can ? 'Click to tick, double-click to open' : '',
    ondblclick: e => { if (can) { e.preventDefault(); open(); } },
    onkeydown: e => {
      if (!can || e.repeat || e.target !== e.currentTarget) return;
      if (e.key === 'Enter') { e.preventDefault(); open(); } else if (e.key === ' ') { e.preventDefault(); toggle(); }
    }, href: '/?design=' + encodeURIComponent(d.id), onclick: e => {
    if (e.ctrlKey || e.metaKey || e.shiftKey) return; // in another tab
    e.preventDefault();
    can ? toggle() : open();
  }}, pick, el('div', {className: 'p'}, picture(f, 'Preview of ' + nameOf(d))),
  el('div', {className: 't'}, el('b', {}, nameOf(d)), el('span', {className: 'd'}, ...dotted(about)),
    d.deleted ? el('div', {}, deletedLabel(f)) : '',
    d.tags.length || d.folders.length ? el('div', {}, ...innermost(d.folders).map(folderLabel), ...d.tags.map(tagLabel)) : ''));
}

// A folder is a group that a design is in by where its files are. Nobody sets it, so it looks unlike a tag.
const folderLabel = folder => el('span', {className: 'tag folder', title: 'In this folder. Move the design to change that.'}, '▸ ' + visible(folder));
// innermost leaves out the folders that others of the list are in.
const innermost = folders => folders.filter(f => !folders.some(g => g.startsWith(f + '/')));

// ---- Ticked designs: move, delete, restore ----

const picked = new Set(); // IDs of designs, from the list or from any group
const known = new Map(); // the designs that a tile was made for, by ID, as they last came from the server
let groupEpoch = 0; // counts what the person did to designs, so that the groups show their designs anew

function drawSelection() {
  for (const id of [...picked]) if (!known.get(id)?.mine) picked.delete(id);
  for (const box of document.querySelectorAll('.pick')) box.checked = picked.has(box.closest('[data-id]').dataset.id);
  const chosen = [...picked].map(id => known.get(id)), anyGone = chosen.some(d => d.deleted), anyThere = chosen.some(d => !d.deleted);
  $('selection').hidden = !picked.size;
  document.body.classList.toggle('picking', picked.size > 0);
  $('sel-count').textContent = plural(picked.size, 'design') + ' ticked';
  $('sel-move').hidden = $('sel-delete').hidden = !anyThere;
  if ($('tagging').open) drawTagging();
  $('sel-restore').hidden = !anyGone;
}

// The index follows a move only when the files have been still for some seconds.
const follows = ' The list follows in a few seconds.';

// each asks for the same of several things, one after the other, and gives what could not be done.
async function each(things, ask) {
  const failed = [];
  for (const thing of things) {
    try { await ask(thing); } catch (e) {
      if (!(e instanceof Refused) || e.status === 401) throw e;
      failed.push(e.message);
    }
  }
  return failed;
}

const showDeleted = () => button('Show deleted', () => go({deleted: true}));

// Deleting a file that others see takes "public" off its design, and restoring does not put it back.
const unshared = ' What was public is not shared any more: add “public” again to share it.';

async function deleteDesigns(ids) {
  const wasPublic = ids.some(id => known.get(id)?.tags.includes('public'));
  const failed = await each(ids, id => api('designs/' + encodeURIComponent(id), {method: 'DELETE'}));
  picked.clear();
  groupEpoch++;
  await refresh();
  if (failed.length) tell(`${plural(ids.length - failed.length, 'design')} deleted. ${failed[0]}`, true);
  else tell(`${plural(ids.length, 'design')} deleted. The files stay in your folder for 30 days, and you can restore them until then.${wasPublic ? unshared : ''}`, false, !view().deleted && showDeleted());
}

async function restoreDesigns(ids) {
  const failed = await each(ids, id => api('designs/' + encodeURIComponent(id) + '/restore', {method: 'POST'}));
  picked.clear();
  groupEpoch++;
  await refresh();
  failed.length ? tell(failed[0], true) : tell(`${plural(ids.length, 'design')} restored.`);
}

let moving = null; // what the dialog is to move: designs or one file

function openMove(what, text) {
  moving = what;
  $('m-what').replaceChildren(...[text].flat());
  $('m-folder').value = '';
  $('move').showModal();
  $('m-folder').focus();
}

$('m-form').onsubmit = doing(async e => {
  e.preventDefault();
  const folder = $('m-folder').value.trim().replace(/^\/+|\/+$/g, '') || '.', body = JSON.stringify({folder}), what = moving;
  const post = path => api(path, {method: 'POST', body, headers: {'Content-Type': 'application/json'}});
  $('move').close();
  if (what.file) {
    await post(`files/${what.file.id}/move`);
    tell(['“', named(base(what.file.path)), '” is in ', named(folderName(folder)), ' now.' + follows]);
    return;
  }
  let done = 0;
  const left = [];
  const failed = await each(what.designs, async id => {
    const r = await (await post('designs/' + encodeURIComponent(id) + '/move')).json();
    done += r.done.length;
    left.push(...r.left);
  });
  picked.clear();
  groupEpoch++;
  drawSelection();
  const problems = [...left.map(f => [named(f.path), ': ', f.message]), ...failed.map(m => [m])];
  if (problems.length) tell([`${plural(done, 'file')} moved to `, named(folderName(folder)), `. ${plural(problems.length, 'file')} stayed: `, ...problems[0], problems.length > 1 ? ` (and ${problems.length - 1} more)` : ''], true);
  else tell([`${plural(done, 'file')} moved to `, named(folderName(folder)), '.' + follows]);
});

$('sel-move').onclick = () => {
  const ids = [...picked].filter(id => !known.get(id)?.deleted);
  openMove({designs: ids}, `${plural(ids.length, 'design')}, with all versions, exports and notes.`);
};
$('sel-delete').onclick = doing(() => deleteDesigns([...picked].filter(id => !known.get(id)?.deleted)));
$('sel-restore').onclick = doing(() => restoreDesigns([...picked].filter(id => known.get(id)?.deleted)));
$('sel-none').onclick = () => { picked.clear(); drawSelection(); };

// ---- Tags of the ticked designs ----

const chosenDesigns = () => [...picked].map(id => known.get(id)).filter(Boolean);

function drawTagging() {
  const designs = chosenDesigns(), counts = new Map();
  for (const d of designs) for (const tag of d.tags) counts.set(tag, (counts.get(tag) || 0) + 1);
  $('g-what').textContent = plural(designs.length, 'design') + ' ticked.';
  const tags = [...counts].sort(([a], [b]) => a.localeCompare(b));
  $('g-has').replaceChildren(...tags.length ? tags.map(([tag, n]) => {
    const label = tagLabel(tag);
    label.append(n < designs.length ? ` on ${n}` : '', button('×', doing(() => tagAll('DELETE', tag)), {ariaLabel: 'Remove the tag ' + tag + ' from all', title: 'Remove from all'}));
    return label;
  }) : [el('span', {className: 'd'}, 'They have no tags yet.')]);
}

// tagAll adds a tag to each ticked design that lacks it, or removes it from each that has it.
async function tagAll(method, tag) {
  const designs = chosenDesigns().filter(d => d.tags.includes(tag) === (method === 'DELETE'));
  const failed = await each(designs, async d => {
    const {tags} = await (await api(`designs/${encodeURIComponent(d.id)}/tags/${encodeURIComponent(tag)}`, {method})).json();
    d.tags = tags; // a tile in a group is made anew only below
  });
  groupEpoch++;
  await refresh();
  drawTagging();
  if (failed.length) tell(failed[0], true);
}

$('sel-tag').onclick = () => { $('g-tag').value = ''; drawTagging(); $('tagging').showModal(); $('g-tag').focus(); };
$('g-form').onsubmit = doing(async e => {
  e.preventDefault();
  const tag = $('g-tag').value.trim().replace(/^#/, '').toLowerCase();
  if (!tag) return;
  if (tag === 'public') { tell('Add “public” on each design by itself: there you see what others would get.', true); return; }
  await tagAll('PUT', tag);
  $('g-tag').value = '';
});

// ---- Groups: the tags and the folders, each with some of what is in it ----

const stripSize = 6;

// Each strip asks for its designs when it comes into view.
const stripSeen = new IntersectionObserver(entries => {
  for (const e of entries) if (e.isIntersecting) { stripSeen.unobserve(e.target); doing(fillStrip)(e.target); }
}, {rootMargin: '300px'});

async function fillStrip(strip) {
  const {query, count} = strip.dataset, {designs} = await get(`designs?${query}&limit=${stripSize}`);
  // The same tiles as in the list: a click ticks one, and what is ticked can be from several groups.
  strip.replaceChildren(...designs.map(d => {
    if (!picked.has(d.id) || !$('tagging').open) known.set(d.id, d);
    const tile = card(known.get(d.id));
    tile.dataset.id = d.id;
    return tile;
  }), count > designs.length ? button(`${count - designs.length} more`, () => strip.previousSibling.click(), {className: 'more'}) : '');
  drawSelection();
}

function groupRow(g) {
  const open = () => go({groups: false, tags: g.tag === undefined ? [] : [g.tag], folder: g.folder || '', q: g.q || ''});
  const strip = el('div', {className: 'strip', data: {query: g.query, count: g.count}});
  stripSeen.observe(strip);
  return el('div', {className: 'g'}, button([g.name, el('i', {}, g.of ? `${g.count} of ${plural(g.of, 'design')} match` : plural(g.count, 'design'))], () => { $('q').value = g.q || ''; open(); }), strip);
}

// With words in the search box, the groups are those whose name has all of them, and those with a design that the
// search finds. The first are shown whole, and of the others what was found.
let groupSearch = {key: '', designs: null}, groupTurn = 0;

async function searchGroups(key, query) {
  const turn = ++groupTurn, designs = await all('designs?' + query, 'designs');
  if (turn !== groupTurn) return;
  groupSearch = {key, designs};
  drawGroups();
}

function drawGroups() {
  const v = view(), on = v.groups;
  $('groups').hidden = !on;
  $('cards').hidden = $('none').hidden = $('more').hidden = $('tags').hidden = on;
  // Within one group neither is where the person is.
  const inGroup = !on && (v.tags.length > 0 || !!v.folder);
  for (const b of $('mode').children) b.ariaPressed = String(!inGroup && !!b.dataset.groups === on);
  if (!on) {
    $('groups-none').textContent = '';
    $('count').textContent = plural(list.total, 'design');
    return;
  }
  $('heading').replaceChildren();
  const scope = 'scope=' + v.scope + (v.deleted ? '&deleted=1' : '');
  let tags = index.tags.filter(t => t.tag).sort((a, b) => a.tag.localeCompare(b.tag))
    .map(t => ({id: 't' + t.tag, epoch: groupEpoch, name: '#' + t.tag, tag: t.tag, count: t.count, query: `${scope}&tag=${encodeURIComponent(t.tag)}`, has: d => d.tags.includes(t.tag)}));
  let none = index.tags.filter(t => !t.tag && t.count).map(t => ({id: 'none', epoch: groupEpoch, name: 'No tags', tag: '', count: t.count, query: `${scope}&tag=`, has: d => !d.tags.length}));
  let folders = index.folders.map(f => ({id: 'f' + f.folder, epoch: groupEpoch, name: '▸ ' + folderName(f.folder), folder: f.folder, count: f.count, query: `${scope}&folder=${encodeURIComponent(f.folder)}`,
    has: d => f.folder === '.' ? d.folder === '.' : d.folders.includes(f.folder)}));
  if (v.q) {
    const words = v.q.toLowerCase().split(/\s+/).filter(Boolean), search = `${scope}&q=${encodeURIComponent(v.q)}`;
    if (groupSearch.key !== search) doing(searchGroups)(search, search);
    const found = groupSearch.key === search ? groupSearch.designs : [];
    const narrow = groups => groups.flatMap(g => {
      if (g.id !== 'none' && words.every(w => g.name.toLowerCase().includes(w))) return [g];
      const n = found.filter(g.has).length;
      return n ? [{...g, of: g.count, count: n, q: v.q, query: `${g.query}&q=${encodeURIComponent(v.q)}`}] : [];
    });
    [tags, none, folders] = [narrow(tags), narrow(none), narrow(folders)];
  }
  const title = (id, text) => ({id, title: text});
  const items = [...tags.length || none.length ? [title('h-tags', 'Tags')] : [], ...tags, ...none, ...folders.length ? [title('h-folders', 'Folders')] : [], ...folders];
  const nothing = !tags.length && !none.length && !folders.length, waiting = v.q && groupSearch.key !== `${scope}&q=${encodeURIComponent(v.q)}`;
  keep($('groups'), index.scope === v.scope && index.deleted === v.deleted && !nothing ? items : [], g => g.title ? el('h3', {}, g.title) : groupRow(g));
  $('count').textContent = waiting ? '' : plural(tags.length + none.length + folders.length, 'group');
  $('groups-none').textContent = !nothing ? '' : waiting ? 'Searching…' : v.q ? 'No group matches, and none has a design that does.' : 'There is nothing to group yet.';
}
// Either button leads out of a single group as well: to all designs, or to all groups.
const home = groups => { $('q').value = ''; go({groups, tags: [], folder: '', q: ''}); };
for (const b of $('mode').children) b.onclick = () => home(!!b.dataset.groups);
$('home').onclick = e => {
  if (e.ctrlKey || e.metaKey || e.shiftKey) return;
  e.preventDefault();
  home(false);
};

// The heading names the group whose designs are listed, when that is one tag or one folder.
function drawHeading() {
  const v = view(), names = [...v.tags.map(t => t ? '#' + t : 'No tags'), ...v.folder ? ['▸ ' + folderName(v.folder)] : []];
  if (v.groups || !names.length) { $('heading').replaceChildren(); return; }
  $('heading').replaceChildren(button('‹ All designs', () => home(false)), button('‹ All groups', () => home(true)),
    el('h2', {}, names.join(' + ')), el('span', {className: 'd'}, plural(list.total, 'design')));
}
$('sel-all').onclick = () => {
  const shown = view().groups ? [...$('groups').querySelectorAll('.c[data-id]')].map(c => known.get(c.dataset.id)) : list.designs;
  for (const d of shown) if (d?.mine) picked.add(d.id);
  drawSelection();
};
$('deleted').onchange = () => go({deleted: $('deleted').checked});

// fileActions are the buttons to move, delete or restore one file of the person's own.
function fileActions(f, mine, small = true) {
  if (!mine || me.read_only) return '';
  const className = small ? 'mini' : '', act = (method, path) => doing(async () => { await api(`files/${f.id}${path}`, {method}); await refresh(); });
  if (f.deleted) return el('span', {}, deletedLabel(f), button('Restore', act('POST', '/restore'), {className, data: {part: 'restore' + f.id}}));
  return el('span', {}, button('Move…', () => openMove({file: f}, ['“', named(base(f.path)), '” alone. Its design stays where its newest version is.']), {className, data: {part: 'move' + f.id}}),
    button('Delete', doing(async () => {
      await api('files/' + f.id, {method: 'DELETE'});
      await refresh();
      tell(['“', named(base(f.path)), '” is deleted. It stays in your folder for 30 days, and you can restore it until then.' + (f.shared ? unshared : '')], false, !view().deleted && showDeleted());
    }), {className, data: {part: 'delete' + f.id}}));
}

const tagLabel = tag => el('span', {className: tag === 'public' ? 'tag public' : 'tag'}, '#' + tag);

// ---- Tags and folders ----

const fewTags = 30;
let index = {scope: null, deleted: false, tags: [], folders: []}, mineTags = [], mineFolders = [], everyTag = false;

async function loadIndex() {
  const {scope, deleted} = view(), ask = '?scope=' + scope + (deleted ? '&deleted=1' : '');
  const [tags, folders] = await Promise.all([all('tags' + ask, 'tags'), all('folders' + ask, 'folders')]);
  if (scope !== view().scope || deleted !== view().deleted) return;
  index = {scope, deleted, tags, folders};
  if (scope === 'mine') {
    mineTags = tags.map(t => t.tag).filter(Boolean);
    mineFolders = folders.map(f => f.folder).filter(f => f !== '.');
    $('known-tags').replaceChildren(...[...new Set(['public', ...mineTags])].map(value => el('option', {value})));
    $('known-folders').replaceChildren(...mineFolders.map(value => el('option', {value})));
  }
  groupSearch = {key: '', designs: null}; // the designs may have changed too
  drawIndex();
  drawGroups();
}

function drawIndex() {
  const v = view();
  for (const b of $('scope').children) b.ariaPressed = String(b.dataset.scope === v.scope);

  // The most used first, and "untagged" last. What the address asks for is there even if no design has it.
  const counts = new Map(index.tags.map(t => [t.tag, t.count]));
  for (const tag of v.tags) if (!counts.has(tag)) counts.set(tag, 0);
  const sorted = [...counts].sort(([a, m], [b, n]) => (a === '') - (b === '') || n - m || a.localeCompare(b));
  const chosen = ([tag]) => v.tags.includes(tag);
  const show = everyTag ? sorted : sorted.filter((t, i) => i < fewTags || chosen(t) || t[0] === '');
  const items = show.map(t => ({id: 't' + t[0], tag: t[0], count: t[1], on: chosen(t)}));
  if (sorted.length > show.length || everyTag) items.push({id: 'more', more: sorted.length - show.length});
  const useful = sorted.length > 1 || v.tags.length; // to see only that everything is untagged helps nobody
  keep($('tags'), useful ? items : [], t => 'more' in t
    ? button(t.more ? plural(t.more, 'more tag') : 'Fewer tags', () => { everyTag = !everyTag; drawIndex(); })
    : button([t.tag || 'untagged', el('i', {}, String(t.count))], () => pick(t.tag), {ariaPressed: String(t.on)}));

  const folders = index.folders.map(f => f.folder);
  if (v.folder && !folders.includes(v.folder)) folders.push(v.folder);
  const text = JSON.stringify(folders);
  if ($('folder').dataset.text !== text) {
    $('folder').dataset.text = text;
    $('folder').replaceChildren(el('option', {value: ''}, 'All folders'), ...folders.map(value => el('option', {value}, folderName(value))));
  }
  $('folder').value = v.folder;
}

// pick turns a tag on or off. No design has a tag and none at once.
function pick(tag) {
  const {tags} = view();
  if (tags.includes(tag)) go({tags: tags.filter(t => t !== tag)});
  else go({tags: tag === '' ? [''] : [...tags.filter(Boolean), tag]});
}

function typed() {
  clearTimeout(typing);
  typing = 0;
  go({}, {typing: true}, history.state?.typing); // one entry in the history for all of the typing
}
$('q').oninput = () => {
  clearTimeout(typing);
  typing = setTimeout(typed, 150);
};
$('sort').onchange = () => go({sort: $('sort').value});
$('folder').onchange = () => go({folder: $('folder').value});
for (const b of $('scope').children) b.onclick = () => go({scope: b.dataset.scope, tags: [], folder: ''});

addEventListener('keydown', e => {
  if (e.key !== '/' || e.ctrlKey || e.metaKey || e.altKey || document.querySelector('dialog[open]') || e.target.closest('input,select,textarea')) return;
  e.preventDefault();
  $('q').select();
});

// A held Enter key presses one button once. The focus can move on to the next, and a button can be ready again.
addEventListener('keydown', e => { if (e.repeat && e.key === 'Enter') e.preventDefault(); }, true);

// ---- Dialogs ----

for (const dialog of document.querySelectorAll('dialog')) {
  for (const b of dialog.querySelectorAll('[data-close]')) b.onclick = () => dialog.close();
  // A click beside it closes it, but not a drag that ends there.
  const beside = e => {
    const r = dialog.getBoundingClientRect();
    return e.target === dialog && (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom);
  };
  let began = false;
  dialog.addEventListener('pointerdown', e => { began = beside(e); });
  // Not the second click of a double click: that opened the dialog, from a tile that opens at one click.
  dialog.addEventListener('click', e => { if (began && e.detail < 2 && beside(e) && dialog.dispatchEvent(new Event('cancel', {cancelable: true}))) dialog.close(); });
  dialog.addEventListener('close', () => { if (dialog.contains($('note'))) { $('note').hidden = true; document.body.append($('note')); } });
}

// A link with data-download is asked for first, so that a refusal is told here and not saved as a file.
addEventListener('click', e => {
  const a = e.target.closest?.('a[data-download]');
  if (!a || e.ctrlKey || e.metaKey || e.shiftKey) return;
  e.preventDefault();
  doing(async () => {
    const r = await fetch(a.href, {method: 'HEAD'}).catch(() => { throw gone(); });
    if (r.ok) location.assign(a.href);
    else throw new Refused(r.status, '', {
      404: 'This file is gone, or no longer shared with you',
      409: 'The file has just changed or can’t be read. The list follows shortly',
      429: 'You are downloading several files already. Try again when one is done',
    }[r.status] || `The file can’t be downloaded now (${r.status})`);
  })();
});

// ---- A design ----

let shown = null; // the open design: its id, what is known of it, its viewer, and the version in it

async function openDesign(id) {
  closeViewer();
  const tile = known.get(id);
  shown = {id, turn: 0, version: null, picked: false, d: null};
  $('d-name').textContent = tile ? nameOf(tile) : '';
  $('d-about').textContent = 'Loading…';
  $('t-version').textContent = $('t-text').textContent = '';
  $('d-tag').value = '';
  $('d-stale').hidden = true;
  $('three').hidden = false;
  $('d-add').hidden = true;
  emptyDesign();
  if (!$('design').open) $('design').showModal();
  $('design').scrollTop = 0;
  await loadDesign();
}

// emptyDesign takes everything of a design off the page, and out of what keep knows. A button of one design must
// never be used again for another.
function emptyDesign() {
  for (const part of ['d-has', 'd-old', 'd-public', 'd-versions', 'd-rest']) keep($(part), [], null);
}

function closeViewer() {
  closeSharing(); // they are about the design that was open
  closeExport();
  shown?.loading?.abort();
  shown?.viewer?.close();
  $('three').querySelector('canvas')?.remove();
  shown = null;
}

$('design').addEventListener('close', () => {
  if ($('design').open) return; // for another one already
  closeViewer();
  if (!view().design) return;
  if (history.state?.opened) { leaving = []; history.back(); } else go({design: ''}, {}, true);
});

async function loadDesign() {
  const at = shown;
  if (!at) return;
  const turn = ++at.turn;
  try {
    const d = await get('designs/' + encodeURIComponent(at.id));
    if (at !== shown || turn !== at.turn) return;
    at.d = d;
    drawDesign();
  } catch (e) {
    if (at !== shown || turn !== at.turn) return;
    if (e.status !== 404) throw e;
    openedNothing();
  }
}

function openedNothing() {
  const {id} = shown;
  closeViewer();
  shown = {id, turn: 0};
  $('d-name').textContent ||= 'No such design';
  $('d-about').textContent = 'This design is gone, or it is not shared with you.';
  $('three').hidden = $('d-add').hidden = $('d-stale').hidden = true;
  emptyDesign();
}

function drawDesign() {
  const at = shown, all = at.d, isPublic = all.tags.includes('public'), withDeleted = view().deleted;
  // What is deleted is left out unless the person asks for it. A design of which everything is deleted is shown as it is.
  const seen = files => withDeleted || all.deleted ? files || [] : (files || []).filter(f => !f.deleted);
  const d = {...all, versions: seen(all.versions), exports: seen(all.exports), loose_exports: seen(all.loose_exports), notes: seen(all.notes), conflicts: seen(all.conflicts)};
  const every = [all.versions, all.exports, all.loose_exports, all.notes, all.conflicts || []].flat(), hiddenNow = every.filter(f => f.deleted).length;
  const own = d.mine && !me.read_only;
  $('d-actions').replaceChildren(...own ? [
    all.deleted ? '' : button('Move…', () => openMove({designs: [d.id]}, ['“', named(nameOf(d)), '”, with all versions, exports and notes.'])),
    all.deleted ? '' : button('Delete', doing(async () => { await deleteDesigns([d.id]); })),
    every.some(f => f.deleted) ? button(all.deleted ? 'Restore' : 'Restore all', doing(() => restoreDesigns([d.id]))) : '',
    all.deleted ? deletedLabel(all.current) : '',
    hiddenNow && !withDeleted && !all.deleted ? button(`Show ${plural(hiddenNow, 'deleted file')}`, () => go({deleted: true}), {className: 'mini'}) : '',
  ] : []);
  $('three').hidden = false;
  $('d-name').textContent = nameOf(d);
  $('d-about').replaceChildren(...dotted([d.folder !== '.' && named(d.folder), plural(d.versions.length, 'version'), !d.mine && el('span', {}, 'shared by ', named(d.owner))]));
  $('d-stale').hidden = !d.stale;

  $('d-folders').replaceChildren(...innermost(d.folders || []).map(folderLabel));
  keep($('d-has'), d.tags.map(id => ({id, design: d.id, mine: d.mine})), ({id: tag, mine}) => {
    const label = tagLabel(tag);
    if (mine) label.append(button('×', doing(() => changeTag(at, 'DELETE', tag)), {ariaLabel: 'Remove the tag ' + tag, title: 'Remove', data: {part: 'x'}}));
    return label;
  });
  $('d-add').hidden = !d.mine;
  keep($('d-old'), d.old_tags?.length ? [{id: 'old', design: d.id, tags: d.old_tags}] : [], ({tags}) => el('div', {}, 'A design that is gone had one of these files. Add its tags: ',
    ...tags.map(tag => button('#' + tag, doing(() => addTag(at, tag)), {data: {part: tag}}))));
  keep($('d-public'), d.mine && isPublic ? [{id: 'public', design: d.id}] : [], () => el('div', {}, 'Everybody who can sign in sees what is marked here, with later versions and changes. ',
    button('What others see', doing(() => showSharing(at)), {data: {part: 'sharing'}})));

  const of = (files, id) => files.filter(f => f.from === id);
  keep($('d-versions'), d.versions.map(file => ({id: file.id, design: d.id, file, exports: of(d.exports, file.id), notes: of(d.notes, file.id), folder: d.folder, mine: d.mine, isPublic})), versionRow);

  const rest = {design: d.id, folder: d.folder, isPublic, mine: d.mine}, lists = [
    {id: 'conflicts', title: 'Conflicting copies', files: d.conflicts || [], hint: 'Syncthing made these, as two computers changed a file at the same time. Compare them with the versions above.'},
    {id: 'loose', title: 'Exports of a version that is gone', files: d.loose_exports},
    {id: 'notes', title: 'Other notes', notes: d.notes.filter(n => !d.versions.some(v => v.id === n.from))},
  ];
  keep($('d-rest'), lists.filter(l => (l.files || l.notes).length).map(l => ({...l, ...rest})), l => el('div', {}, el('b', {}, l.title),
    l.hint ? el('div', {className: l.id === 'conflicts' ? 'w' : 'd'}, l.hint) : '',
    l.files ? fileList(l.files, l) : '', ...(l.notes || []).map(n => note(n, l))));
  chooseVersion();
}

// others says whether other people see a file of a public design, and if not, why.
function others(f, {folder, isPublic}) {
  if (!isPublic || f.shared === undefined || f.kind === 'conflict') return '';
  if (f.shared) return el('span', {className: 'tag public'}, 'Others see this');
  if (f.hidden) return el('span', {className: 'w'}, `${f.hidden} To share it, remove the tag “public” and add it again. You see the list of all that is shared first.`);
  if (folderOf(f.path) !== folder) return el('span', {className: 'd'}, 'Only you see this, as it is in another folder than the design.');
  const why = f.kind === 'design' ? 'it was elsewhere in your library before' : 'it was elsewhere in your library before, or its name fits another design too';
  return el('span', {className: 'w'}, `Only you see this, as ${why}. If you remove the tag “public” and add it again, what was elsewhere is shared too.`);
}

const where = (f, folder) => named(folderOf(f.path) === folder ? base(f.path) : f.path);
const hrefOf = f => '/api/v1/files/' + f.id;

function fileList(files, design) {
  return el('ul', {}, ...files.map(f => el('li', {className: f.deleted ? 'f gone' : 'f'}, el('a', {href: hrefOf(f), title: 'Download', data: {download: '', part: f.id}}, where(f, design.folder)),
    el('span', {className: 'd'}, ` ${day(f.modified)} · ${size(f.size)} `), others(f, design), fileActions(f, design.mine))));
}

const longestNote = 1e6;
function note(f, design) {
  const text = el('pre', {}, 'Loading…');
  const link = el('a', {href: hrefOf(f), data: {download: '', part: 'get' + f.id}}, 'Download');
  return el('details', {data: {part: f.id}, ontoggle: async e => {
    if (!e.target.open || text.dataset.asked) return;
    text.dataset.asked = 'yes';
    try {
      text.textContent = f.size > longestNote ? 'This note is too long to show here.' : await (await api('files/' + f.id)).text() || '(empty)';
    } catch (e) { text.textContent = e.message; delete text.dataset.asked; }
  }}, el('summary', {data: {part: 's' + f.id}}, 'Notes: ', where(f, design.folder)), text, link, ' ', others(f, design), fileActions(f, design.mine));
}

function versionRow(v) {
  const f = v.file, {status, reason, detail} = f.conversion, label = f.version || 'Original';
  const preview = picture(f, `Preview of ${label}`), again = v.mine && (status === 'failed' || status === 'waiting' && reason);
  return el('div', {className: f.deleted ? 'v gone' : 'v'},
    status === 'ready' ? button(preview, () => {
      shown.picked = true;
      showVersion(f);
      $('three').scrollIntoView({block: 'nearest', behavior: 'smooth'});
    }, {className: 'p k', title: 'Show in 3D', ariaLabel: `Show ${label} in 3D`, data: {part: '3d'}}) : el('div', {className: 'p'}, el('span', {}, stateText[status])),
    el('div', {}, el('b', {}, label), el('div', {className: 'f'}, where(f, v.folder)),
      el('div', {className: 'd'}, `Saved ${day(f.modified)} · ${size(f.size)}`), others(f, v),
      reason ? el('div', {className: 'w'}, reason) : '',
      detail ? el('details', {data: {part: 'detail'}}, el('summary', {className: 'd', data: {part: 'details'}}, 'Details'), el('pre', {}, detail)) : '',
      el('div', {className: 'actions'},
        el('a', {className: 'button', href: hrefOf(f), data: {download: '', part: 'get'}}, 'Download'),
        status === 'ready' ? button('Export 3MF', () => openExport(v), {data: {part: '3mf'}}) : '',
        again ? button('Try again', doing(async () => { await api(`files/${f.id}/retry`, {method: 'POST'}); await refresh(); }), {data: {part: 'again'}}) : '',
        fileActions(f, v.mine, false)),
      v.exports.length ? el('details', {open: v.exports.length < 6, data: {part: 'exports'}}, el('summary', {data: {part: 'more'}}, plural(v.exports.length, 'export')), fileList(v.exports, v)) : '',
      ...v.notes.map(n => note(n, v))));
}

// chooseVersion shows the newest version that has a 3D view, unless the person has picked one.
function chooseVersion() {
  // Of the versions that are listed: a deleted one only if those are asked for.
  const {d, version, picked} = shown, versions = d.versions.filter(v => view().deleted || !v.deleted);
  const ready = versions.filter(v => v.conversion.status === 'ready');
  const f = picked && versions.find(v => v.id === version?.id) || ready.find(v => !v.deleted) || ready[0];
  $('three').classList.toggle('none', !f);
  if (!f) {
    shown.loading?.abort();
    shown.version = shown.source = null;
    if (shown.viewer) { shown.viewer.close(); shown.viewer = null; $('three').querySelector('canvas').remove(); }
    $('t-version').textContent = '';
    const {status, reason} = d.current.conversion;
    $('t-text').textContent = [stateText[status] + (/…$/.test(stateText[status]) ? '' : '.'), reason].filter(Boolean).join(' ');
  } else if (f.conversion.status === 'ready' && shown.source !== thumbnail(f)) showVersion(f);
  mark();
}

function mark() {
  for (const row of $('d-versions').children) {
    const on = row.dataset.id === shown.version?.id;
    row.classList.toggle('on', on);
    row.querySelector('.k')?.setAttribute('aria-pressed', on);
  }
}

const hint = matchMedia('(pointer:coarse)').matches ? 'drag to turn, two fingers to zoom and move, double-tap to reset'
  : 'drag to turn, scroll to zoom, right-drag to move, double-click to reset';

// showVersion swaps the model in the viewer, and keeps the angle.
async function showVersion(f) {
  const at = shown, label = f.version || 'Original', text = $('t-text');
  at.loading?.abort();
  const loading = at.loading = new AbortController();
  at.version = f;
  at.source = thumbnail(f); // it changes whenever the 3D view does
  mark();
  $('t-version').textContent = label;
  text.textContent = 'Loading…';
  try {
    if (!at.viewer) { // before the download, which is in vain without one
      const canvas = el('canvas', {tabIndex: 0, role: 'img'});
      $('three').prepend(canvas);
      try { at.viewer = new Viewer(canvas); } catch (e) { canvas.remove(); throw e; }
    }
    const mesh = parseMesh(await (await api(`files/${f.id}/mesh`, {signal: loading.signal})).arrayBuffer());
    if (at !== shown || loading.signal.aborted) return;
    at.viewer.canvas.ariaLabel = `3D model of ${nameOf(at.d)}, ${label}. The arrow keys turn it, plus and minus zoom, 0 resets.`;
    at.viewer.set(mesh);
    text.textContent = `${mesh.size.map(x => x.toFixed(1)).join(' × ')} mm · ${hint}`;
  } catch (e) {
    if (at !== shown || loading.signal.aborted) return;
    if (e instanceof Refused) at.source = null; // the next change tries again, which would not help otherwise
    at.viewer?.clear();
    text.textContent = e.message;
    if (e.status === 401) failed(e);
  }
}

// ---- Tags of a design, and sharing it ----

// at is the design as it was open when the person asked. Another may be open by now.
async function changeTag(at, method, tag, headers = {}) {
  const {tags} = await (await api(`designs/${encodeURIComponent(at.id)}/tags/${encodeURIComponent(tag)}`, {method, headers})).json();
  if (at === shown) {
    at.turn++; // what was asked before this doesn't know it yet
    at.d.tags = tags;
    drawDesign();
  }
  refresh();
}

async function addTag(at, text) {
  const tag = text.trim().replace(/^#/, '').toLowerCase();
  if (!tag || at.d.tags.includes(tag)) return;
  if (tag === 'public') await showSharing(at);
  else await changeTag(at, 'PUT', tag);
}

$('d-add').onsubmit = e => {
  e.preventDefault();
  doing(async () => {
    const at = shown, text = $('d-tag').value;
    await addTag(at, text);
    if (at === shown && $('d-tag').value === text) $('d-tag').value = '';
  })();
};

const paths = list => el('ul', {}, ...list.map(p => el('li', {className: 'f'}, named(p))));
const partsOf = (sharing, kind) => [...new Set(sharing.files.flatMap(f => f[kind] || []))].sort();

let asking = null; // what the sharing dialog is about: the design as it was open, the list, and if it is being shared

function closeSharing() {
  asking = null;
  $('sharing').close();
}
$('sharing').addEventListener('close', () => { if (!$('sharing').open) asking = null; });
$('sharing').addEventListener('cancel', e => { if (asking?.busy) e.preventDefault(); });

// showSharing lists what others see, and asks before anything becomes public.
let looking = null; // the design whose list is on its way
// The window says if it is still asked: what closes it is told later, and a busy browser may take keys before that.
const stillAsking = () => asking && $('sharing').open;
async function showSharing(at) {
  if (looking === at || stillAsking()) return;
  looking = at;
  let now;
  try { now = await sharingOf(at); } finally { if (looking === at) looking = null; }
  if (at !== shown || stillAsking()) return;
  asking = {at, ...now};
  drawSharing();
  if (!$('sharing').open) $('sharing').showModal();
  $('s-no').focus();
}

async function sharingOf(at) {
  const r = await api(`designs/${encodeURIComponent(at.id)}/sharing`);
  return {etag: r.headers.get('ETag'), s: await r.json()};
}

// followSharing keeps the open list up to date. The person must have a moment to see that it is another one.
async function followSharing(refused = false) {
  const ask = asking;
  if (!ask || ask.busy) return;
  const now = await sharingOf(ask.at).catch(e => { if (e.status !== 404) throw e; }); // the design itself says that it is gone
  if (!now || ask !== asking || ask.busy || !refused && now.etag === ask.etag && now.s.public === ask.s.public) return;
  asking = {...ask, ...now, changed: true, wait: true};
  drawSharing();
  const next = asking;
  setTimeout(() => { next.wait = false; if (next === asking) drawSharing(); }, 1000);
}

function drawSharing() {
  const {at, s, changed, busy, wait} = asking, linked = partsOf(s, 'linked'), missing = partsOf(s, 'missing'), name = named(nameOf(at.d));
  $('s-title').replaceChildren(...s.public ? ['What others see of “', name, '”'] : ['Share “', name, '” with everybody?']);
  $('s-list').replaceChildren(...[
    changed && el('p', {className: 'w', role: 'status'}, 'This list has just changed.', s.public ? '' : ' Nothing is shared yet. Look at it again.'),
    el('p', {}, `Everybody who can sign in here ${s.public ? 'sees' : 'will see'} this design, and can download ${s.files.length === 1 ? 'this file' : `these ${s.files.length} files`}:`),
    paths(s.files.map(f => f.path)),
    linked.length && el('p', {}, `They also see ${linked.length === 1 ? 'this linked part' : `these ${linked.length} linked parts`} in the 3D view, even if private. They can’t download ${linked.length === 1 ? 'it' : 'them'}:`),
    linked.length && paths(linked),
    missing.length && el('p', {}, 'These linked files are missing now. If they turn up, others will see them too:'),
    missing.length && paths(missing),
    (linked.length || missing.length) && el('p', {}, 'The FreeCAD file of an assembly contains the paths of its linked parts, so others can read those. Later changes to linked parts show too.'),
    (linked.length || missing.length) && !s.public && el('p', {className: 'w'}, 'If somebody else made this design, code in it could give the files that it links to away. Share it only if everybody may have them.'),
    el('p', {}, 'New versions of this design will be shared as well. If one links to other files than these, others don’t see it, and of the exports and notes they see only those in this list, until you remove the tag “public” and add it again.'),
    !s.complete && el('p', {className: 'w'}, 'This list may be incomplete, as it can’t be told what every file links to.'),
  ].filter(Boolean));
  $('s-yes').hidden = s.public;
  $('s-yes').textContent = busy ? 'Sharing…' : 'Share with everybody';
  $('s-yes').disabled = !!(busy || wait);
  $('s-no').textContent = s.public ? 'Close' : 'Don’t share';
  $('s-no').disabled = !!busy;
}

$('s-yes').onclick = doing(async () => {
  const ask = asking;
  if (!ask || ask.busy || ask.wait || ask.at !== shown) return;
  const {at} = ask, name = named(nameOf(at.d));
  ask.busy = true;
  drawSharing();
  try {
    await changeTag(at, 'PUT', 'public', {'If-Match': ask.etag}); // only what the list says
    if (ask === asking) closeSharing();
    tell(['“', name, '” is shared now. Everybody who can sign in sees it.']);
  } catch (e) {
    ask.busy = false;
    if (ask === asking) drawSharing();
    if (e.code === 'changed') {
      if (ask === asking) await followSharing(true);
      else tell(['“', name, '” was not shared, as the list of what others would see has changed.'], true);
    } else if (e.code === 'offline') tell(['The answer did not arrive, so “', name, '” may be shared now. Look at its tags when the server can be reached again.'], true);
    else if (e.status === 401) throw e;
    else tell(['“', name, '” was not shared. ' + e.message], true);
  }
});

// ---- Making a 3MF of a version, to download or for Bambuddy ----

let choosing = null; // what the export dialog is about: a version, its list of bodies, and what is chosen
const jobs = new Map(); // by the version's ID, what is being made of it. It goes on when the dialog closes
const results = new Map(); // by the version's ID, what came of the last job, for when its dialog is opened again

function closeExport() {
  choosing = null;
  $('export').close();
}
$('export').addEventListener('close', () => { if (!$('export').open) choosing = null; });

// openExport asks which bodies of a version to export. All that its buttons do is about that version, and
// the list of bodies that the person sees.
function openExport({file, design, mine}) {
  if (shown?.id !== design) return;
  const x = choosing = {file, mine, list: null, ticked: new Set(), folder: null, picked: null, folders: null, wait: false, result: results.get(file.id),
    sent: null, choices: new Map(), bodies: el('div'), targets: el('div'), others: el('div'), status: el('div', {role: 'status'})};
  x.download = button('Download', () => startExport(x, 'download'), {className: 'main'});
  x.send = button('Send to Bambuddy', () => startExport(x, 'bambuddy'));
  $('e-title').replaceChildren('3MF of “', named(base(file.path)), '”');
  $('e-body').replaceChildren(x.bodies,
    el('p', {className: 'd'}, 'Bambu Studio sets each body on the plate by itself, so there they don’t keep their heights.'),
    x.targets, x.others, el('div', {className: 'actions'}, x.download, x.send), x.status);
  x.send.hidden = true;
  drawJob(x);
  if (!$('export').open) $('export').showModal();
  loadBodies(x);
  loadTargets(x);
}

// followExport asks again for a list that could not be had, such as while the version is converted.
const followExport = async () => { if (choosing && !choosing.list) await loadBodies(choosing); };

async function loadBodies(x, changed = false) {
  const turn = x.turn = (x.turn || 0) + 1;
  x.list = null;
  x.changed ||= changed;
  drawJob(x);
  let list;
  try { list = await get(`files/${x.file.id}/3mf`); } catch (e) {
    if (turn !== x.turn) return;
    if (e.status === 401) signedOut();
    x.bodies.replaceChildren(...[x.changed && el('p', {className: 'w'}, 'This version has just changed, so nothing was made.'),
      el('p', {className: 'w'}, e.message, ' ', e.status === 401 ? signInAgain() : e.code === 'not_ready' ? 'The list comes by itself.' : button('Try again', () => loadBodies(x)))].filter(Boolean));
    return;
  }
  if (turn !== x.turn) return;
  x.list = list;
  x.ticked = new Set(list.bodies.filter(b => b.ticked).map(b => b.name));
  if (x.changed) { // the person must have a moment to see that it is another list
    x.wait = true;
    setTimeout(() => { x.wait = false; drawJob(x); }, 1000);
  }
  drawBodies(x);
  x.changed = false;
  drawJob(x);
}

function drawBodies(x) {
  const {bodies} = x.list, boxes = bodies.map(b => el('input', {type: 'checkbox', checked: x.ticked.has(b.name), onchange: e => {
    e.target.checked ? x.ticked.add(b.name) : x.ticked.delete(b.name);
    drawJob(x);
  }}));
  const all = on => () => {
    x.ticked = new Set(on ? bodies.map(b => b.name) : []);
    for (const box of boxes) box.checked = on;
    drawJob(x);
  };
  // Of others' linked parts there is only the place in the list, as their names can be those of private files.
  const label = b => !x.mine && b.kind === 'link' ? 'Linked part ' + b.name.replace('#', '') : named(blank(b.label) ? b.name : b.label);
  const about = b => [x.mine && b.kind === 'link' && 'linked part', !b.visible && 'hidden in FreeCAD'].filter(Boolean).join(', ');
  x.bodies.replaceChildren(...[
    x.changed && el('p', {className: 'w'}, 'This version has just changed, so nothing was made. This is its list now: choose again.'),
    el('p', {}, 'Each body becomes an object of its own:'),
    el('ul', {className: 'bodies'}, ...bodies.map((b, i) => el('li', {}, el('label', {}, boxes[i], el('span', {className: 'f'}, label(b), ' ', el('span', {className: 'd'}, about(b))))))),
    bodies.length > 2 && el('div', {className: 'actions'}, button('All', all(true)), button('None', all(false))),
  ].filter(Boolean));
}

// picker is a field to choose one of many: what is typed shows only the options with that text in them. Text is not a
// choice until an option is taken: value is null as long as it differs, so that nothing goes to the option before it.
let pickers = 0;
function picker(label) {
  const list = el('div', {id: 'options-' + ++pickers, role: 'listbox', className: 'options', popover: 'manual', ariaLabel: label});
  const hint = el('span', {id: list.id + '-hint', className: 'w', ariaLive: 'polite'}); // not a status: the dialog has one
  const field = el('input', {role: 'combobox', autocomplete: 'off', autocapitalize: 'off', spellcheck: false, disabled: true, value: 'Loading…', ariaAutoComplete: 'list', ariaExpanded: 'false'});
  field.setAttribute('aria-controls', list.id);
  field.setAttribute('aria-describedby', hint.id);
  let options = [], shown = [], active = -1, chosen = null, typing = false, listening = null, moved = false;
  const pick = {
    field, onchange() {}, ontyping() {},
    parts: [el('label', {}, label + ' ', field), ' ', hint, list],
    get value() { return typing ? null : chosen; },
    set value(v) { chosen = v; settle(); },
    set options(all) { options = all; }, // {value, text}; an empty value stands for none
  };
  const settle = () => {
    typing = false;
    field.value = options.find(o => o.value === chosen)?.text ?? '';
    field.placeholder = chosen === null ? 'Choose a folder' : '';
    hint.textContent = '';
  };
  const mark = i => {
    active = i;
    for (const [k, o] of shown.entries()) o.line.ariaSelected = String(k === i);
    if (shown[i]) { field.setAttribute('aria-activedescendant', shown[i].line.id); shown[i].line.scrollIntoView({block: 'nearest'}); } else field.removeAttribute('aria-activedescendant');
  };
  const place = () => {
    if (!field.isConnected) { close(); return; }
    const r = field.getBoundingClientRect(), v = visualViewport, below = v.offsetTop + v.height - r.bottom - 12, above = r.top - v.offsetTop - 12, up = below < 200 && above > below;
    Object.assign(list.style, {left: r.left + 'px', width: r.width + 'px', maxHeight: Math.max(80, Math.min(320, up ? above : below)) + 'px',
      top: up ? 'auto' : r.bottom + 4 + 'px', bottom: up ? innerHeight - r.top + 4 + 'px' : 'auto'});
  };
  const close = () => {
    listening?.abort();
    listening = null;
    if (list.isConnected) list.hidePopover();
    field.ariaExpanded = 'false';
    field.removeAttribute('aria-activedescendant');
  };
  const open = () => {
    const wanted = typing ? field.value.trim().toLowerCase() : '';
    shown = options.filter(o => o.text.toLowerCase().includes(wanted)).map((o, i) => ({...o, line: el('div', {id: `${list.id}-${i}`, role: 'option', onclick: () => take(o.value)}, el('bdi', {}, o.text))}));
    if (wanted) shown.sort((a, b) => !a.value - !b.value); // none is not what Enter should take first
    list.replaceChildren(...shown.length ? shown.map(o => o.line) : [el('div', {className: 'd'}, 'Nothing matches.')]);
    if (typing) hint.textContent = shown.length ? 'Choose one from the list.' : 'Nothing matches. Choose one from the list.';
    moved = false;
    if (!listening) {
      listening = new AbortController();
      const {signal} = listening;
      addEventListener('scroll', e => { if (e.target !== list) place(); }, {capture: true, signal});
      for (const target of [window, visualViewport]) target.addEventListener('resize', place, {signal});
      list.showPopover();
      field.ariaExpanded = 'true';
    }
    place();
    mark(wanted ? shown.length ? 0 : -1 : shown.findIndex(o => o.value === chosen));
  };
  const take = value => {
    const other = value !== chosen;
    pick.value = value;
    close();
    if (other) pick.onchange(); else pick.ontyping();
  };
  list.onmousedown = e => e.preventDefault(); // the field keeps the focus
  // After a click on selected text the browser would put the cursor there, and undo what onclick selects.
  field.onmousedown = () => { if (!listening && !typing) field.setSelectionRange(0, 0); };
  field.onclick = () => {
    if (listening) return;
    if (!typing) field.select(); // so that typing replaces it
    open();
  };
  field.oninput = () => {
    typing = true;
    hint.textContent = 'Choose one from the list.'; // at once, as nothing must move when the person clicks elsewhere
    pick.ontyping();
    open();
  };
  field.onblur = close;
  field.onkeydown = e => {
    if (e.isComposing) return;
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      if (!listening) open();
      else if (shown.length) { moved = true; mark(e.key === 'ArrowDown' ? (active + 1) % shown.length : (active < 1 ? shown.length : active) - 1); }
    } else if (e.key === 'Enter' && !e.repeat) {
      e.preventDefault();
      if (!listening) open(); else if (shown[active]) take(shown[active].value);
    } else if (e.key === 'Tab' && listening && moved && shown[active]) { // as a list would: what the arrows came to is chosen
      take(shown[active].value);
    } else if (e.key === 'Escape' && (listening || typing)) { // and the dialog stays open
      e.preventDefault();
      settle();
      close();
      pick.ontyping();
    }
  };
  return pick;
}

// foldersFor fills a picker with the folders of Bambuddy, and chooses the wanted one, by its ID. It gives the paths by ID
// as text, if the wanted one is missing, and what went wrong. If Bambuddy can't be asked, the wanted one is there as saved.
async function foldersFor(pick, wanted) {
  let folders, problem = null;
  try { ({folders} = await get('bambuddy/folders')); } catch (e) { problem = e; folders = wanted ? [wanted] : []; }
  const paths = new Map([['', ''], ...folders.map(f => [String(f.id), f.path])]), id = String(wanted?.id ?? ''), missing = !paths.has(id);
  pick.options = [...paths].map(([value, path]) => ({value, text: value ? visible(path) : '(no folder)'}));
  pick.value = missing ? null : id;
  return {paths, missing, problem};
}

// loadTargets finds out if the person can send to Bambuddy, and which folders are there. The default folder is chosen
// at first. If that is gone, the person has to choose, so that nothing goes elsewhere unnoticed.
async function loadTargets(x) {
  const turn = x.asked = (x.asked || 0) + 1, current = () => x === choosing && turn === x.asked;
  x.folders = x.sent = null;
  x.others.replaceChildren();
  drawJob(x);
  const again = () => button('Try again', () => loadTargets(x));
  try {
    const {on, key, folder} = await get('bambuddy');
    if (!current()) return;
    x.send.hidden = !on || !key;
    if (!on) { x.targets.replaceChildren(); return; }
    if (!key) {
      x.targets.replaceChildren(el('p', {}, 'To send it to Bambuddy, save your API key first. ', button('Set up Bambuddy', () => $('open-account').click())));
      return;
    }
    const pick = picker('Folder in Bambuddy');
    x.targets.replaceChildren(el('p', {}, ...pick.parts), el('p', {className: 'd'}, 'If you send the same file again, Bambuddy keeps both copies.'));
    const wanted = x.picked || folder, {paths, missing, problem} = await foldersFor(pick, wanted);
    if (!current()) return;
    x.folder = pick.value;
    pick.ontyping = () => {
      x.folder = pick.value;
      drawJob(x);
    };
    pick.onchange = () => {
      x.picked = {id: pick.value, path: paths.get(pick.value)}; // for this file only
      pick.ontyping();
    };
    if (missing) {
      x.targets.append(el('p', {className: 'w', role: 'status'}, x.picked ? 'The folder “' : 'Your default folder “', named(wanted.path),
        '” is no longer there, or you can’t add files to it. Choose where to send this file.'));
    }
    if (problem) x.targets.append(el('p', {className: 'w'}, 'The folders can’t be shown. ', problem.message, ' ', keyRefused(problem) ? changeKey() : again()));
    x.folders = paths;
    if (problem && keyRefused(problem)) x.sent = []; // and sending will say so again
    else await loadSent(x);
  } catch (e) {
    if (!current()) return;
    x.targets.replaceChildren(el('p', {className: 'w'}, e.message, ' ', e.status === 401 ? signInAgain() : again()));
  } finally { if (current()) drawJob(x); }
}

// loadSent lists what else the person has sent of this design, to tick what goes once the new file has arrived. Until it is
// there, nothing can be sent, so that nothing is removed which the person has not seen.
async function loadSent(x) {
  if (!x.folders) return; // loadTargets is not done, and will come here
  const asked = x.asked, turn = x.sentTurn = (x.sentTurn || 0) + 1, current = () => x === choosing && asked === x.asked && turn === x.sentTurn;
  x.sent = null;
  drawJob(x);
  let sent = [];
  try {
    ({sent} = await get(`files/${x.file.id}/sent`));
    if (!current()) return;
    drawSent(x, sent);
  } catch (e) {
    if (!current()) return;
    if (e.status === 401) signedOut();
    x.others.replaceChildren(el('p', {className: 'w'}, 'What you have sent before can’t be shown, so nothing will be removed. ', e.message, ' ',
      e.status === 401 ? signInAgain() : keyRefused(e) ? changeKey() : button('Try again', () => loadSent(x))));
  }
  x.sent = sent;
  drawJob(x);
}

function drawSent(x, sent) {
  if (!sent.length) { x.others.replaceChildren(); return; }
  const line = f => {
    // A choice that was made by hand stays while the list is loaded again, if the file is still as it was.
    const choice = x.choices.get(f.id);
    if (!f.seen) f.ticked = false;
    else if (choice?.seen === f.seen) f.ticked = choice.ticked;
    const box = el('input', {type: 'checkbox', checked: f.ticked, disabled: !f.seen, onchange: () => {
      f.ticked = box.checked;
      x.choices.set(f.id, {seen: f.seen, ticked: f.ticked});
    }});
    const folder = f.folder ? x.folders.get(String(f.folder)) || f.folder_name || 'another folder' : '';
    const about = [folder && named(folder), 'sent ' + day(f.time), {same: 'the same version', newer: 'a newer version'}[f.order], f.moved && 'moved since then'];
    return el('li', {}, el('label', {}, box, el('span', {className: 'f'}, named(f.name), ' ', el('span', {className: 'd'}, ...dotted(about)),
      ...f.sent_as ? [el('span', {className: 'd'}, ' · it was “', named(f.sent_as), '” when you sent it')] : [],
      ...f.problem ? [el('span', {className: 'w'}, ' It can’t be removed from here. ', f.problem)] : [])));
  };
  x.others.replaceChildren(el('p', {}, 'Also in Bambuddy. Tick what to remove:'), el('ul', {className: 'sent'}, ...sent.map(line)),
    el('p', {className: 'd'}, 'What you tick goes to Bambuddy’s trash once the new file has arrived. Files that were sliced from it stay.'));
}

const keyRefused = e => e.code === 'bambuddy_key' || e.code === 'bambuddy_rights';
const changeKey = () => button('Change your API key', () => $('open-account').click());

// drawJob shows how far the version of a dialog is, and lets nothing start twice.
function drawJob(x) {
  const job = jobs.get(x.file.id), ready = x.list && !x.wait && !job && x.ticked.size > 0;
  x.download.disabled = !ready;
  x.send.disabled = !ready || !x.folders || x.folder === null || !x.sent;
  for (const c of x.bodies.querySelectorAll('input, button')) c.disabled = !!job; // what is being made is as chosen before
  for (const c of x.targets.querySelectorAll('input')) c.disabled = !!job || !x.folders;
  for (const c of x.others.querySelectorAll('button')) c.disabled = !!job;
  for (const [i, c] of x.others.querySelectorAll('input').entries()) c.disabled = !!job || !x.sent?.[i]?.seen;
  const none = x.list && !job && !x.ticked.size;
  const now = job ? job.text : none ? 'Choose at least one body.' : '';
  if (x.now === now && x.told === x.result) return; // or it would be read out again
  x.now = now;
  x.told = x.result;
  x.status.replaceChildren(...now ? [el('p', {}, now), job && el('progress', {ariaLabel: now})].filter(Boolean) : x.result || []);
  if (x.status.firstChild) x.status.scrollIntoView({block: 'nearest'}); // on a phone it can be further down
}

const pause = ms => new Promise(ok => setTimeout(ok, ms));
const lookFirst = 'It may have arrived in Bambuddy all the same, so look there before you send it again.';

// startExport makes a 3MF of what is chosen in x, and tells what came of it in the dialog, or over the page if that is
// about something else by then.
async function startExport(x, to) {
  const {file, list} = x, push = to === 'bambuddy';
  if (x !== choosing || !list || x.wait || !x.ticked.size || jobs.has(file.id) || push && (!x.folders || x.folder === null || !x.sent)) return;
  const wanted = {to, bodies: [...x.ticked], bodies_id: list.bodies_id}, folder = push && x.folders.get(x.folder);
  if (push && x.folder) wanted.folder = Number(x.folder);
  const ticked = push ? x.sent.filter(f => f.ticked) : []; // as they are now, whatever is ticked or loaded later
  if (ticked.length) wanted.remove = ticked.map(({id, seen}) => ({id, seen}));
  const say = text => {
    jobs.set(file.id, {text});
    if (choosing?.file.id === file.id) drawJob(choosing);
  };
  // The dialog can have been closed and opened again for the same version.
  const end = (parts, wrong, link, stay = wrong || !!link) => {
    jobs.delete(file.id);
    const at = choosing?.file.id === file.id && choosing, result = [el('p', {className: wrong ? 'w' : ''}, ...parts, ' ', link || '')];
    results.set(file.id, at ? result : [result[0].cloneNode(true)]); // the note over the page needs the link itself
    if (!at) { tell(parts, stay, ...link ? [link] : []); return; }
    at.result = result;
    drawJob(at);
    if (link && !wrong && at === x) link.click();
  };
  x.result = null;
  results.delete(file.id);
  say('FreeCAD is making the 3MF. That can take a few minutes…');
  let name = named(base(file.path).replace(/\.[^.]*$/, '') + '.3mf');
  try {
    const job = await finished(await begun(file, wanted), say);
    name = named(job.name);
    const where = folder ? [', in the folder “', named(folder), '”'] : [];
    if (push && job.unconfirmed) {
      end(['Bambuddy says that it has “', name, '”', ...where, '. ', el('span', {className: 'w'}, 'That could not be confirmed: ', job.unconfirmed, ' So look there. ',
        ticked.length ? 'Nothing was removed, and this file' : 'This file', ' will not be in the list of what you have sent.')], false, null, true);
    } else if (push) end(['“', name, '” is in Bambuddy now', ...where, '.', ...removed(job, ticked)], false, null, !!job.removals?.some(r => r.state !== 'trashed'));
    if (push && choosing?.file.id === file.id) loadSent(choosing);
    if (!push) end(['“', name, '” is ready.'], false, el('a', {className: 'button', href: job.result, data: {download: ''}}, 'Save it'));
  } catch (e) {
    if (!(e instanceof Refused)) console.error(e);
    if (e.status === 401) signedOut();
    const why = e.status === 401 ? 'You are signed out.' : e instanceof Refused ? e.message : 'Something went wrong in this page.';
    const parts = ['“', name, push ? '” was not sent. ' : '” was not made. ', why];
    if (e.unclear && push) parts.splice(2, 2, `”: it is not known what came of it. ${why} ${lookFirst}`);
    else if (e.code === 'bambuddy_failed') parts[2] = '”: '; // the message says if it may have arrived
    if (ticked.length) parts.push(e.unclear ? ' What you ticked may have been removed.' : ' Nothing was removed.');
    if (e.detail) parts.push(el('details', {}, el('summary', {}, 'Details'), el('pre', {}, e.detail)));
    end(parts, true, e.status === 401 ? signInAgain() : push && keyRefused(e) ? changeKey() : null);
    const at = choosing?.file.id === file.id && choosing;
    if (!at) return;
    if (push && !/^(no_)?bambuddy_(key|off|folder)$/.test(e.code)) loadSent(at);
    if (e.code === 'changed' || e.code === 'not_ready') { at.result = null; results.delete(file.id); await loadBodies(at, true); }
    if (/^(no_)?bambuddy_(key|off|folder)$/.test(e.code)) loadTargets(at);
  }
}

// removed tells what became of the files that were ticked, by the names they had then. Those that were gone before are not mentioned.
function removed(job, ticked) {
  const name = f => ['“', named(ticked.find(t => t.id === f.id).name), '”'];
  const all = job.removals || [], gone = all.filter(f => f.state === 'trashed');
  const words = {deleted: f => [' Removed for good: ', ...name(f), '. '], unknown: f => [' It is not known whether ', ...name(f), ' was removed. '], kept: f => [' Not removed: ', ...name(f), '. ']};
  return [...gone.length ? [' Moved to Bambuddy’s trash: ', ...gone.flatMap((f, i) => i ? [', ', ...name(f)] : name(f)), '.'] : [],
    ...all.filter(f => words[f.state]).map(f => el('span', {className: 'w'}, ...words[f.state](f), f.reason))];
}

// begun asks for a job. If no answer comes, the server may have started it.
async function begun(file, wanted) {
  try {
    return await (await api(`files/${file.id}/3mf`, {method: 'POST', body: JSON.stringify(wanted)})).json();
  } catch (e) {
    if (e instanceof Refused && e.code !== 'offline' && e.code !== 'unknown') throw e;
    throw Object.assign(new Refused(0, 'offline', 'The server’s answer did not arrive.'), {unclear: true});
  }
}

// finished waits for the end of a job. While the server can't be reached, or is busy, it goes on asking.
async function finished(job, say) {
  const steps = {making: 'FreeCAD is making the 3MF. That can take a few minutes…', sending: 'Sending it to Bambuddy…', removing: 'It has arrived in Bambuddy. Removing what you ticked…'};
  for (let wait = 500; steps[job.state]; wait = Math.min(1.3 * wait, 3000)) {
    await pause(wait);
    try {
      job = await get('jobs/' + job.id);
      if (steps[job.state]) say(steps[job.state]);
    } catch (e) {
      if (e.status === 401) throw Object.assign(e, {unclear: true});
      if (e.status === 404) {
        throw Object.assign(new Refused(404, 'not_found', 'The server has stopped meanwhile, or the design has changed or is no longer shared.'), {unclear: true});
      }
      if (e.code !== 'offline' && ![429, 502, 503, 504].includes(e.status)) throw Object.assign(e, {unclear: true});
      say('The server can’t be reached. Trying again…');
    }
  }
  if (job.state === 'done') return job;
  throw Object.assign(new Refused(200, job.error, job.message), {detail: job.detail});
}

// ---- Uploads ----

const accepted = /\.(fcstd|3mf|stl|step|stp|md)$/i;
const largest = () => `${me.max_upload >> 20} MB`;
let uploads = [], uploading = false;

function openUpload(files = []) {
  if (out) tellSignedOut();
  if (!me || out) return;
  if (me.read_only) { tell('Your folder is read-only here, so nothing can be uploaded.', true); return; }
  if (!$('upload').open) {
    if (!uploading && !uploads.some(u => u.state === 'sending')) uploads = [];
    const folder = shown?.d?.mine ? shown.d.folder : view().scope === 'mine' ? view().folder : '';
    $('u-folder').value = folder === '.' ? '' : folder;
    $('u-files').value = '';
    $('u-hint').textContent = `FCStd, 3mf, stl, step, stp and md files, up to ${largest()} each. You can also drop files anywhere on this page.`;
    $('upload').showModal();
  }
  for (const file of files) {
    const u = {file, state: 'chosen', text: size(file.size)};
    if (!accepted.test(file.name)) Object.assign(u, {state: 'refused', text: 'This kind of file can’t be uploaded.'});
    else if (file.size > me.max_upload) Object.assign(u, {state: 'refused', text: `This file is larger than ${largest()}.`});
    uploads.push(u);
  }
  drawUploads();
}

function drawUploads() {
  $('u-list').replaceChildren(el('ul', {}, ...uploads.map(u => {
    u.bar = u.state === 'sending' ? el('progress', {max: 1, value: u.part || 0, ariaLabel: 'Sent so far'}) : '';
    return el('li', {className: 'f'}, el('b', {}, visible(u.path || u.file.name)), ' ', u.bar, el('div', {className: u.state === 'saved' || u.state === 'chosen' || u.state === 'sending' ? 'd' : 'w'}, u.text, ' ', u.link || ''),
      el('div', {className: 'actions'}, ...(u.state === 'exists' ? [button('Save as next version', () => send(u, 'next')), u.there && button('Replace the file there', () => send(u, 'replace'))].filter(Boolean)
        : u.state === 'failed' ? [button('Try again', () => send(u))] : [])));
  })));
  $('u-start').hidden = !uploads.some(u => u.state === 'chosen');
  $('u-start').disabled = uploading;
}

// put sends a file. Only XMLHttpRequest tells how much has been sent.
const put = (u, query, headers) => new Promise((resolve, reject) => {
  const x = new XMLHttpRequest();
  x.open('PUT', '/api/v1/files?' + new URLSearchParams(query));
  for (const [k, v] of Object.entries(headers)) x.setRequestHeader(k, v);
  x.upload.onprogress = e => { u.part = e.loaded / e.total; if (u.bar) u.bar.value = u.part; };
  x.onload = () => {
    if (x.status >= 300) { reject(refusal(x.status, x.responseText)); return; }
    let saved;
    try { saved = JSON.parse(x.responseText); } catch { /* said below */ }
    if (saved?.path) resolve(saved);
    else reject(new Refused(x.status, 'unknown', 'The server’s answer can’t be read, so the file may not be saved'));
  };
  x.onerror = () => reject(new Refused(0, 'offline', 'The upload broke off, or the file can’t be read'));
  x.send(u.file);
});

async function send(u, how) {
  const query = {path: u.path}, headers = {};
  Object.assign(u, {state: 'sending', text: 'Sending…', link: '', part: 0});
  drawUploads();
  try {
    if (how === 'next') query.as = 'next-version';
    if (how === 'replace') {
      query.path = u.there.path;
      headers['If-Match'] = `"${u.there.sha256}"`;
    }
    const saved = await put(u, query, headers);
    const next = /\.fcstd$/i.test(saved.path) ? 'It shows up in the list in a few seconds.' : 'It shows up at the design with the same name, if there is one.';
    Object.assign(u, {state: 'saved', path: saved.path, file: null, text: `${how === 'replace' ? 'Replaced. The old file is kept for 30 days: see under your name.' : 'Saved.'} ${next}`});
  } catch (e) {
    Object.assign(u, {state: 'failed', text: e.message});
    if (e.status === 401) { signedOut(); Object.assign(u, {text: 'You are signed out.', link: signInAgain()}); }
    // What can be done about a path that is taken. Replacing needs to name what is there.
    if (e.code === 'exists' || e.code === 'changed' && e.there) {
      const {there} = e;
      Object.assign(u, {state: 'exists', there, text: e.message + (there ? ` It is “${visible(there.path)}”, was saved ${day(there.modified)} and has ${size(there.size)}.` : '')});
    }
  }
  drawUploads();
}

$('u-start').onclick = async () => {
  const folder = $('u-folder').value.trim().replace(/^\/+|\/+$/g, '');
  uploading = true;
  for (const u of uploads.filter(u => u.state === 'chosen')) {
    u.path = (folder ? folder + '/' : '') + u.file.name;
    await send(u);
  }
  uploading = false;
  drawUploads();
};
$('u-files').onchange = () => { openUpload($('u-files').files); $('u-files').value = ''; };
$('open-upload').onclick = () => openUpload();

addEventListener('dragover', e => { if (e.dataTransfer.types.includes('Files')) e.preventDefault(); });
addEventListener('drop', e => {
  if (!e.dataTransfer.types.includes('Files')) return;
  e.preventDefault(); // or the browser would leave this page for the file
  openUpload(e.dataTransfer.files);
});
addEventListener('beforeunload', e => { if (jobs.size || uploads.some(u => u.state === 'sending')) e.preventDefault(); });

// ---- The person: tokens, replaced files, signing out ----

$('open-account').onclick = doing(async () => {
  $('a-name').textContent = visible(me.name);
  $('a-about').textContent = `Your folder in the library is “${visible(me.folder)}”.` + (me.read_only ? ' It is read-only here, so nothing can be uploaded.' : '');
  $('a-out').hidden = me.local;
  $('a-secret').replaceChildren();
  $('a-bambuddy').replaceChildren();
  if (!$('account').open) $('account').showModal();
  await Promise.all([loadTokens(), loadReplaced(), loadKey()]);
});
$('account').addEventListener('close', () => { // a secret must not stay
  if ($('account').open) return;
  keyTurn++;
  $('a-secret').replaceChildren();
  $('a-bambuddy').replaceChildren();
  if (choosing) loadTargets(choosing);
});

// loadKey shows whether there is a Bambuddy key, and with one the default folder. The server never tells the key itself.
// It gives the line for what is told, and why the folders can't be had, or nothing if this is out of date.
let keyTurn = 0;
async function loadKey(...told) {
  const turn = ++keyTurn, {on, problem, key, folder, remove_older: older} = await get('bambuddy'), status = el('p', {role: 'status'}, ...told);
  if (turn !== keyTurn) return;
  if (!on) { $('a-bambuddy').replaceChildren(el('p', {className: 'd'}, sentence(problem))); return; }
  const field = el('input', {type: 'password', maxLength: 200, required: true, autocomplete: 'off'}), folders = el('div'), save = el('button', {}, key ? 'Replace the key' : 'Save the key');
  const remove = key && button('Delete the key', doing(async () => {
    if (!confirm('Delete your Bambuddy key here? In Bambuddy it stays valid until you delete it there.')) return;
    await api('bambuddy/key', {method: 'DELETE'});
    await loadKey('The key is deleted here.');
  }));
  $('a-bambuddy').replaceChildren(
    el('p', {className: 'd'}, 'With an API key of yours, 3MF files can be sent to Bambuddy, where they belong to you. You make the key in Bambuddy. It needs “Manage Library” and “Read Status” there.'),
    el('p', {}, key ? 'Your key is saved. It is not shown again.' : 'You have not saved a key.'),
    el('form', {className: 'actions', onsubmit: e => {
      e.preventDefault();
      if (save.disabled) return;
      doing(async () => {
        save.disabled = true;
        try { await api('bambuddy/key', {method: 'PUT', body: JSON.stringify({key: field.value})}); } finally { save.disabled = false; }
        field.value = '';
        const tried = await loadKey('The key is saved. Trying it…');
        if (tried) tried.status.textContent = tried.problem ? 'The key is saved, but could not be tried. ' + tried.problem.message : 'The key is saved, and Bambuddy accepts it.';
      })();
    }}, el('label', {}, 'API key ', field), save, remove),
    folders, status);
  if (!key) return;
  const pick = picker('Default folder');
  folders.append(el('p', {}, ...pick.parts), el('p', {className: 'd'}, 'It is chosen at first when you send a file. You can choose another for each file.'));
  const olderBox = el('input', {type: 'checkbox', checked: older, onchange: doing(async () => {
    const on = olderBox.checked;
    olderBox.disabled = true;
    status.textContent = '';
    let saved = !on;
    try {
      await api('bambuddy/remove-older', {method: on ? 'PUT' : 'DELETE'});
      saved = on;
      status.textContent = on ? 'Older versions will be ticked for removal.' : 'Older versions will not be ticked any more.';
      if (choosing && !$('account').open) loadTargets(choosing);
    } finally {
      olderBox.checked = saved;
      olderBox.disabled = false;
      if (document.activeElement === document.body) olderBox.focus();
    }
  })});
  folders.append(el('p', {}, el('label', {}, olderBox, ' Remove older versions')),
    el('p', {className: 'd'}, 'When you send a version, the older ones that you have sent are ticked for removal at first. You see the list each time before anything is sent.'));
  const found = await foldersFor(pick, folder);
  if (turn !== keyTurn) return;
  if (found.problem) {
    folders.append(el('p', {className: 'w'}, 'The folders can’t be shown. ', found.problem.message, ' ', keyRefused(found.problem) ? '' : button('Try again', doing(() => loadKey()))));
    return {status, problem: found.problem};
  }
  const gone = found.missing ? el('p', {className: 'w'}, 'Your default folder “', named(folder.path), '” is no longer there, or you can’t add files to it.') : null;
  if (gone) folders.append(gone);
  pick.field.disabled = false;
  let saved = pick.value;
  pick.onchange = doing(async () => {
    const id = pick.value;
    pick.field.disabled = true; // one after the other
    status.textContent = '';
    try {
      await api('bambuddy/folder', id ? {method: 'PUT', body: JSON.stringify({id: Number(id), path: found.paths.get(id)})} : {method: 'DELETE'});
      saved = id;
      status.textContent = 'The default folder is saved.';
      gone?.remove();
      if (choosing && !$('account').open) loadTargets(choosing); // it was closed before this was saved
    } finally {
      pick.value = saved;
      pick.field.disabled = false;
      if (document.activeElement === document.body) pick.field.focus();
    }
  });
  return {status};
}

async function loadTokens() {
  const tokens = await all('tokens', 'tokens');
  $('a-tokens').replaceChildren(tokens.length ? el('ul', {}, ...tokens.map(t => el('li', {className: 'f'}, el('b', {}, visible(t.name)), ' ',
    el('span', {className: 'd'}, [t.write ? 'reads and writes' : 'only reads', 'made ' + day(t.created), t.expires ? (new Date(t.expires) < new Date() ? 'ended ' : 'until ') + day(t.expires) : 'without an end',
      t.used ? 'last used ' + day(t.used) : 'never used'].join(' · ')), ' ',
    button('Delete', doing(async () => {
      if (!confirm(`Delete the token “${visible(t.name)}”? What uses it stops working.`)) return;
      await api('tokens/' + encodeURIComponent(t.id), {method: 'DELETE'});
      await loadTokens();
    }), {ariaLabel: 'Delete the token ' + visible(t.name)})))) : el('p', {className: 'd'}, 'You have no tokens.'));
}

let making = false;
$('a-new').onsubmit = e => {
  e.preventDefault();
  if (making) return;
  doing(async () => {
    making = true;
    const wanted = {name: $('a-token').value, write: !!$('a-write').value};
    if ($('a-until').value) wanted.expires = new Date($('a-until').value + 'T23:59:59').toISOString();
    let token;
    try { ({token} = await (await api('tokens', {method: 'POST', body: JSON.stringify(wanted)})).json()); } finally { making = false; }
    if (!$('account').open) $('account').showModal(); // closed meanwhile, but this is the only time to see the secret
    const field = el('input', {readOnly: true, value: token, ariaLabel: 'The new token', onfocus: () => field.select()});
    const copy = button('Copy', async () => {
      try { await navigator.clipboard.writeText(token); copy.textContent = 'Copied'; } catch { field.focus(); }
    });
    $('a-secret').replaceChildren(el('div', {}, 'The new token “', named(wanted.name), '”. Copy it now, as it is not shown again.'), field, copy);
    e.target.reset();
    await loadTokens();
  })();
};

async function loadReplaced() {
  const files = await all('replaced', 'files');
  const unknown = files.some(f => base(f.path) === 'unknown name');
  $('a-replaced').replaceChildren(unknown ? el('p', {className: 'd'}, 'Of a file with “unknown name”, only its folder is known. The server stopped during an upload and saved it here. Download it to see what it is.') : '', files.length ? el('ul', {}, ...files.map(f => el('li', {className: 'f'},
    el('a', {href: '/api/v1/replaced/' + encodeURIComponent(f.id), title: 'Download', data: {download: ''}}, named(f.path)),
    el('span', {className: 'd'}, ` replaced ${day(f.time)} · ${size(f.size)}`)))) : el('p', {className: 'd'}, 'There are none.'));
}

// ---- Staying up to date ----

let stream, retry, wait = 1000, refreshing = false, refreshAgain = false;

// refresh asks for everything on the page again. While it runs, more wishes for it become one.
async function refresh() {
  refreshAgain = true;
  if (refreshing) return;
  refreshing = true;
  try {
    while (refreshAgain) {
      refreshAgain = false;
      await whoami();
      await Promise.all([load(), loadIndex(), loadDesign(), followSharing(), followExport()]);
      if (view().design && !shown && !leaving) route();
    }
  } catch (e) {
    if (e.status === 401) signedOut();
    else if (e.code === 'offline') { offline = true; banner(); }
    else failed(e);
  } finally { refreshing = false; }
}

// follow keeps a connection open that tells when to refresh. A page that nobody sees has none, because
// browsers allow only six for all their tabs.
function follow() {
  clearTimeout(retry);
  stream?.close();
  if (document.hidden) return;
  stream = new EventSource('/api/v1/events');
  stream.onopen = () => { wait = 1000; refresh(); }; // something may have changed before it
  stream.addEventListener('changed', refresh);
  stream.onerror = () => {
    stream.close();
    clearTimeout(retry);
    retry = setTimeout(async () => {
      await refresh();
      if (!out) follow();
    }, wait);
    wait = Math.min(2 * wait, 60_000);
  };
}

document.addEventListener('visibilitychange', follow);

(async () => {
  route();
  await refresh();
  if (!out) follow();
})();
