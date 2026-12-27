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
  note.replaceChildren(el('span', {className: 'f'}, ...[message].flat()), ...more, button('OK', () => { note.hidden = true; }));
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
    sort: p.get('sort') === 'name' ? 'name' : 'recent', design: p.get('design') || ''};
}

function filterOf(v) {
  const p = new URLSearchParams();
  if (v.q) p.set('q', v.q);
  for (const tag of v.tags) p.append('tag', tag);
  if (v.folder) p.set('folder', v.folder);
  if (v.scope !== 'mine') p.set('scope', v.scope);
  if (v.sort !== 'recent') p.set('sort', v.sort);
  return p;
}

let typing = 0;   // a timer, while what is typed is not in the address yet
let leaving = null; // what to do once the history has gone back, which takes a moment

// go changes what is shown. The state says how the entry in the history came about.
function go(change, state = {}, replace = false) {
  if (leaving) { leaving.push(() => go(change, state, replace)); return; }
  if (typing) typed(); // so that going back leads to it
  const v = {...view(), q: $('q').value.trim(), ...change}, p = filterOf(v);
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
  if (!me) return;
  drawIndex();
  if (list.filter !== filterOf(v).toString()) doing(load)();
  if (index.scope !== v.scope) doing(loadIndex)();
  if (v.design !== shown?.id) v.design ? doing(openDesign)(v.design) : $('design').close();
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
    if (at !== list || loading) return;
    const have = new Set(at.designs.map(d => d.id));
    at.designs.push(...page.designs.filter(d => !have.has(d.id)));
    at.next = page.next;
  } finally { loadingMore = false; }
  drawCards();
}

// It says so only when the end comes near, so it is asked again after each change of the list.
const nearEnd = new IntersectionObserver(([e]) => { if (e.isIntersecting) doing(loadMore)(); }, {rootMargin: '1200px'});

function drawCards() {
  const {designs, total, next} = list, v = view(), filtered = v.q || v.tags.length || v.folder;
  $('count').textContent = plural(total, 'design');
  keep($('cards'), designs, card);
  nearEnd.unobserve($('more'));
  if (next) nearEnd.observe($('more'));
  if (total) $('none').replaceChildren();
  else if (filtered) $('none').replaceChildren('No design matches.', button('Show all', () => { $('q').value = ''; go({q: '', tags: [], folder: ''}); }));
  else if (v.scope === 'shared') $('none').replaceChildren('Nobody shares a design with you.');
  else $('none').replaceChildren('You have no designs yet. Files that arrive in your folder show up here by themselves.');
}

function card(d) {
  const f = d.current, about = [f.version, day(d.modified), d.versions > 1 && plural(d.versions, 'version'), d.exports > 0 && plural(d.exports, 'export'), !d.mine && el('span', {}, 'by ', named(d.owner))];
  return el('a', {className: 'c', href: '/?design=' + encodeURIComponent(d.id), onclick: e => {
    if (e.ctrlKey || e.metaKey || e.shiftKey) return; // in another tab
    e.preventDefault();
    go({design: d.id}, {opened: true});
  }}, el('div', {className: 'p'}, picture(f, 'Preview of ' + nameOf(d))),
  el('div', {className: 't'}, el('b', {}, nameOf(d)), el('span', {className: 'd'}, ...dotted(about)),
    d.tags.length ? el('div', {}, ...d.tags.map(tagLabel)) : ''));
}

const tagLabel = tag => el('span', {className: tag === 'public' ? 'tag public' : 'tag'}, '#' + tag);

// ---- Tags and folders ----

const fewTags = 30;
let index = {scope: null, tags: [], folders: []}, mineTags = [], mineFolders = [], everyTag = false;

async function loadIndex() {
  const {scope} = view();
  const [tags, folders] = await Promise.all([all('tags?scope=' + scope, 'tags'), all('folders?scope=' + scope, 'folders')]);
  if (scope !== view().scope) return;
  index = {scope, tags, folders};
  if (scope === 'mine') {
    mineTags = tags.map(t => t.tag).filter(Boolean);
    mineFolders = folders.map(f => f.folder).filter(f => f !== '.');
    $('known-tags').replaceChildren(...[...new Set(['public', ...mineTags])].map(value => el('option', {value})));
    $('known-folders').replaceChildren(...mineFolders.map(value => el('option', {value})));
  }
  drawIndex();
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
  dialog.addEventListener('click', e => { if (began && beside(e) && dialog.dispatchEvent(new Event('cancel', {cancelable: true}))) dialog.close(); });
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
  const known = list.designs.find(d => d.id === id);
  shown = {id, turn: 0, version: null, picked: false, d: null};
  $('d-name').textContent = known ? nameOf(known) : '';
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
  closeSharing(); // it is about the design that was open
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
  const at = shown, {d} = at, isPublic = d.tags.includes('public');
  $('three').hidden = false;
  $('d-name').textContent = nameOf(d);
  $('d-about').replaceChildren(...dotted([d.folder !== '.' && named(d.folder), plural(d.versions.length, 'version'), !d.mine && el('span', {}, 'shared by ', named(d.owner))]));
  $('d-stale').hidden = !d.stale;

  keep($('d-has'), d.tags.map(id => ({id, design: d.id, mine: d.mine})), ({id: tag, mine}) => {
    const label = tagLabel(tag);
    if (mine) label.append(button('×', doing(() => changeTag(at, 'DELETE', tag)), {ariaLabel: 'Remove the tag ' + tag, title: 'Remove', data: {part: 'x'}}));
    return label;
  });
  $('d-add').hidden = !d.mine;
  keep($('d-old'), d.old_tags?.length ? [{id: 'old', design: d.id, tags: d.old_tags}] : [], ({tags}) => el('div', {}, 'A design that is gone had one of these files. Add its tags: ',
    ...tags.map(tag => button('#' + tag, doing(() => addTag(at, tag)), {data: {part: tag}}))));
  keep($('d-public'), d.mine && isPublic ? [{id: 'public', design: d.id}] : [], () => el('div', {}, 'Everybody who can sign in sees this design, with later versions and changes. ',
    button('What others see', doing(() => showSharing(at)), {data: {part: 'sharing'}})));

  const of = (files, id) => files.filter(f => f.from === id);
  keep($('d-versions'), d.versions.map(file => ({id: file.id, design: d.id, file, exports: of(d.exports, file.id), notes: of(d.notes, file.id), folder: d.folder, mine: d.mine, isPublic})), versionRow);

  const rest = {design: d.id, folder: d.folder, isPublic}, lists = [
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
  if (folderOf(f.path) !== folder) return el('span', {className: 'd'}, 'Only you see this, as it is in another folder than the design.');
  const why = f.kind === 'design' ? 'it was elsewhere in your library before' : 'it was elsewhere in your library before, or its name fits another design too';
  return el('span', {className: 'w'}, `Only you see this, as ${why}. If you remove the tag “public” and add it again, what was elsewhere is shared too.`);
}

const where = (f, folder) => named(folderOf(f.path) === folder ? base(f.path) : f.path);
const hrefOf = f => '/api/v1/files/' + f.id;

function fileList(files, design) {
  return el('ul', {}, ...files.map(f => el('li', {className: 'f'}, el('a', {href: hrefOf(f), title: 'Download', data: {download: '', part: f.id}}, where(f, design.folder)),
    el('span', {className: 'd'}, ` ${day(f.modified)} · ${size(f.size)} `), others(f, design))));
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
  }}, el('summary', {data: {part: 's' + f.id}}, 'Notes: ', where(f, design.folder)), text, link, ' ', others(f, design));
}

function versionRow(v) {
  const f = v.file, {status, reason, detail} = f.conversion, label = f.version || 'Original';
  const preview = picture(f, `Preview of ${label}`), again = v.mine && (status === 'failed' || status === 'waiting' && reason);
  return el('div', {className: 'v'},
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
        again ? button('Try again', doing(async () => { await api(`files/${f.id}/retry`, {method: 'POST'}); await refresh(); }), {data: {part: 'again'}}) : ''),
      v.exports.length ? el('details', {open: v.exports.length < 6, data: {part: 'exports'}}, el('summary', {data: {part: 'more'}}, plural(v.exports.length, 'export')), fileList(v.exports, v)) : '',
      ...v.notes.map(n => note(n, v))));
}

// chooseVersion shows the newest version that has a 3D view, unless the person has picked one.
function chooseVersion() {
  const {d, version, picked} = shown, ready = d.versions.filter(v => v.conversion.status === 'ready');
  const f = picked && d.versions.find(v => v.id === version?.id) || ready[0];
  $('three').classList.toggle('none', !f);
  if (!f) {
    shown.version = null;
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
async function showSharing(at) {
  const now = await sharingOf(at);
  if (at !== shown) return;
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
    el('p', {}, 'New versions of this design will be shared as well.'),
    !s.complete && el('p', {className: 'w'}, 'This list may be incomplete, as not everything could be read.'),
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
addEventListener('beforeunload', e => { if (uploads.some(u => u.state === 'sending')) e.preventDefault(); });

// ---- The person: tokens, replaced files, signing out ----

$('open-account').onclick = doing(async () => {
  $('a-name').textContent = visible(me.name);
  $('a-about').textContent = `Your folder in the library is “${visible(me.folder)}”.` + (me.read_only ? ' It is read-only here, so nothing can be uploaded.' : '');
  $('a-out').hidden = me.local;
  $('a-secret').replaceChildren();
  $('account').showModal();
  await Promise.all([loadTokens(), loadReplaced()]);
});
$('account').addEventListener('close', () => $('a-secret').replaceChildren()); // a secret must not stay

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
      await Promise.all([load(), loadIndex(), loadDesign(), followSharing()]);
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
