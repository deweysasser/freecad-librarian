// Tests of the page in a real browser, with a made-up library and converter. They need google-chrome, and
// playwright-core in a folder outside this repo, as nothing of npm belongs in it:
//
//   npm install --ignore-scripts --prefix /some/folder playwright-core
//   make test-page PLAYWRIGHT=/some/folder/node_modules/playwright-core
//
// That builds the server and tells this file where it is, in SERVER.
//
// The server runs this file too, with "--convert", as its converter.
'use strict';
const fs = require('node:fs'), path = require('node:path'), os = require('node:os'), net = require('node:net'), zlib = require('node:zlib');

// convert answers requests as internal/convert describes. A "design" here is a text: "box 10 20 30", or BAD, or SKETCH.
// After it can come "bodies Lid,-Pin,@Leg": what it consists of. "-" is hidden, "~" a solid, and "@" a link.
function convert() {
  let data = Buffer.alloc(0);
  const frame = (header, body) => {
    const h = Buffer.from(JSON.stringify(header)), n = Buffer.alloc(4), m = Buffer.alloc(8);
    n.writeUInt32BE(h.length);
    m.writeBigUInt64BE(BigInt(body.length));
    process.stdout.write(Buffer.concat([n, h, m, body]));
  };
  process.stdin.on('data', chunk => {
    data = Buffer.concat([data, chunk]);
    for (;;) {
      if (data.length < 4) return;
      const n = data.readUInt32BE();
      if (data.length < 12 + n) return;
      const end = 12 + n + Number(data.readBigUInt64BE(4 + n));
      if (data.length < end) return;
      const request = JSON.parse(data.subarray(4, 4 + n)), text = data.subarray(12 + n, end).toString();
      data = data.subarray(end);
      if (request.op === 'end') process.exit();
      const size = text.match(/box (\d+) (\d+) (\d+)/);
      const bodies = (text.match(/bodies (\S+)/)?.[1].split(',') ?? []).map(b => ({name: b.replace(/^[-~@]+/, ''), label: b.replace(/^[-~@]+/, '') + ' <i>',
        kind: b.includes('@') ? 'link' : b.includes('~') ? 'solid' : 'body', visible: !b.includes('-')}));
      if (request.op === '3mf') {
        if (text.includes('NO3MF')) frame({id: request.id, reason: 'failed', detail: 'Said by FreeCAD <b>'}, Buffer.alloc(0));
        else frame({id: request.id}, zip({'[Content_Types].xml': '', '3D/3dmodel.model': '3mf of ' + request.bodies.map(b => b.label ?? b).join(',') + ' '}));
      } else if (size) frame({id: request.id, bodies}, box(size.slice(1).map(Number)));
      else frame({id: request.id, reason: text.includes('SKETCH') ? 'empty' : 'failed', detail: text.includes('SKETCH') ? '' : 'Said by FreeCAD <b>'}, Buffer.alloc(0));
    }
  });
}

// design is a FreeCAD file, as far as this program and the converter above read it: a zip with links to other files.
const design = (text, ...links) => zip({'Document.xml': `<Document><!-- ${text} -->${links.map(l => `<XLink file="${l}" name="Body"/>`).join('')}</Document>`});

function zip(files) {
  const locals = [], centrals = [];
  let at = 0;
  for (const [file, text] of Object.entries(files)) {
    const name = Buffer.from(file), body = Buffer.from(text), common = Buffer.alloc(26); // from the version needed to the length of the extra field
    common.writeUInt16LE(20);
    common.writeUInt32LE(zlib.crc32(body), 10);
    common.writeUInt32LE(body.length, 14);
    common.writeUInt32LE(body.length, 18);
    common.writeUInt16LE(name.length, 22);
    const local = Buffer.concat([Buffer.from('PK\x03\x04'), common, name, body]), rest = Buffer.alloc(14);
    rest.writeUInt32LE(at, 10);
    at += local.length;
    locals.push(local);
    centrals.push(Buffer.concat([Buffer.from('PK\x01\x02\x14\0'), common, rest, name]));
  }
  const central = Buffer.concat(centrals), end = Buffer.alloc(18);
  end.writeUInt16LE(centrals.length, 4);
  end.writeUInt16LE(centrals.length, 6);
  end.writeUInt32LE(central.length, 8);
  end.writeUInt32LE(at, 12);
  return Buffer.concat([...locals, central, Buffer.from('PK\x05\x06'), end]);
}

function box(size) {
  const max = Math.max(...size), faces = [[0, 2, 1, 1, 2, 3], [4, 5, 6, 5, 7, 6], [0, 1, 4, 1, 5, 4], [2, 6, 3, 3, 6, 7], [0, 4, 2, 2, 4, 6], [1, 3, 5, 3, 7, 5]].flat();
  const b = Buffer.alloc(24 + 4 * faces.length + 6 * 8);
  b.writeUInt32LE(8, 0);
  b.writeUInt32LE(faces.length / 3, 4);
  [...size, max].forEach((v, i) => b.writeFloatLE(v, 8 + 4 * i));
  faces.forEach((v, i) => b.writeUInt32LE(v, 24 + 4 * i));
  for (let v = 0; v < 8; v++) size.forEach((s, k) => b.writeUInt16LE(v >> k & 1 ? Math.floor(65535 * s / max) : 0, 24 + 4 * faces.length + 6 * v + 2 * k));
  return b;
}

if (process.argv.includes('--convert')) convert();
else tests();

function tests() {
  const {test, before, after, beforeEach, afterEach} = require('node:test'), assert = require('node:assert/strict'), {spawn} = require('node:child_process');
  const {chromium} = require(process.env.PLAYWRIGHT);
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'page-')), library = path.join(dir, 'library');
  let server, base, browser, page, problems;

  // A Bambuddy with one key and two folders. What arrives is in got; hold makes it wait, and broken hangs up after that.
  // What it has is in files, by ID, and gone is what it was asked to remove.
  const kitchen = [{id: 7, name: 'Kitchen', children: [{id: 8, name: 'Lids <b>', children: []}]}], prints = {got: [], hold: null, broken: false, folders: kitchen, files: new Map(), gone: [], next: 1};
  const bambuddy = require('node:http').createServer(async (r, w) => {
    const chunks = [];
    for await (const c of r) chunks.push(c);
    const answer = (status, v) => { w.writeHead(status, {'Content-Type': 'application/json'}); w.end(JSON.stringify(v)); };
    if (r.headers['x-api-key'] !== 'bb_good') return answer(401, {detail: 'no'});
    const id = Number(r.url.match(/^\/api\/v1\/library\/files\/(\d+)$/)?.[1]), found = prints.files.get(id), body = Buffer.concat(chunks);
    if (r.url === '/api/v1/auth/me') return answer(200, {id: 3, permissions: ['library:delete_own']});
    if (id && !found) return answer(404, {detail: 'File not found'});
    if (id && r.method === 'GET') return answer(200, {id, ...found});
    if (r.method === 'DELETE') { prints.gone.push(id); prints.files.delete(id); return answer(200, {status: 'success', trashed: true}); }
    if (r.method === 'GET') return prints.folders ? answer(200, prints.folders) : answer(500, {});
    prints.got.push({url: r.url, text: body.toString()});
    await prints.hold;
    if (prints.broken) return r.socket.destroy();
    const content = body.subarray(body.indexOf('\r\n\r\n') + 4, body.lastIndexOf('\r\n--')), folder = Number(new URL(r.url, 'http://x').searchParams.get('folder_id'));
    prints.files.set(prints.next, {filename: body.toString().match(/filename="([^"]*)"/)[1], file_path: 'archive/library/files/x.3mf', file_size: content.length,
      file_hash: require('node:crypto').createHash('sha256').update(content).digest('hex'), folder_id: folder || null, folder_name: null, created_by_id: 3, is_external: false});
    if (prints.forget) prints.files.delete(prints.next); // it says that it has it, but no
    answer(200, {id: prints.next++});
  });

  const put = (name, text) => {
    const file = path.join(library, name);
    fs.mkdirSync(path.dirname(file), {recursive: true});
    fs.writeFileSync(file, text);
  };
  const freePort = () => new Promise(ok => { const s = net.createServer().listen(0, '127.0.0.1', () => { const {port} = s.address(); s.close(() => ok(port)); }); });
  const stop = () => new Promise(ok => { server.once('exit', ok); server.kill(); });
  const api = async (target, options) => (await fetch(base + '/api/v1/' + target, options)).json();

  async function start(user, withBambuddy = true) {
    const listen = '127.0.0.1:' + await freePort();
    base = 'http://' + listen;
    server = spawn(process.env.SERVER, ['serve', '--listen', listen, '--data', path.join(dir, 'data'), '--library', library, '--local-user', user,
      '--converter', `exec:${process.execPath} ${__filename} --convert`], {stdio: ['ignore', 'ignore', 'inherit'], env: {PATH: process.env.PATH, HOME: dir,
      LIBRARIAN_KEY: Buffer.alloc(32, 7).toString('base64'), FCL_BAMBUDDY_URL: withBambuddy ? `http://127.0.0.1:${bambuddy.address().port}` : ''}});
    await until(async () => (await fetch(base + '/healthz')).ok);
  }
  async function until(check, seconds = 40) {
    for (const end = Date.now() + 1000 * seconds; ; await new Promise(ok => setTimeout(ok, 100))) {
      if (await Promise.resolve().then(check).catch(() => false)) return;
      if (Date.now() > end) assert.fail('waited too long for ' + check);
    }
  }
  const tag = async (name, ...tags) => {
    const {designs} = await api('designs?scope=mine&limit=500');
    for (const t of tags) assert.ok((await fetch(`${base}/api/v1/designs/${designs.find(d => d.name === name).id}/tags/${t}`, {method: 'PUT'})).ok);
  };

  const idOf = async name => (await api('designs?scope=mine&limit=500')).designs.find(d => d.name === name).id;
  const areShared = async () => (await api('designs?scope=mine&tag=public')).designs.map(d => d.name);

  const folderField = () => page.getByRole('combobox', {name: 'Folder in Bambuddy'});
  const chooseFolder = async (field, folder) => {
    await field.click();
    await field.pressSequentially(folder);
    await page.getByRole('option', {name: folder, exact: true}).click();
  };

  const cards = () => page.locator('#cards .c b').allTextContents();
  const open = async (name, address = '/?sort=name') => {
    await page.goto(base + address);
    await page.locator('.c', {has: page.getByText(name, {exact: true})}).dblclick(); // one click ticks it
    await page.locator('#d-versions .v').first().waitFor();
  };
  const sees = (selector, text, seconds = 10) => page.locator(selector, {hasText: text}).first().waitFor({timeout: 1000 * seconds});
  const choose = (...files) => page.setInputFiles('#u-files', files.map(([name, text]) => ({name, mimeType: '', buffer: Buffer.from(text)})));
  // As when the session has ended.
  const endSession = () => page.route('**/api/v1/**', r => r.fulfill({status: 401, contentType: 'application/json', body: '{"error":"signed_out","message":"Sign in again, or check the token."}'}));

  before(async () => {
    fs.mkdirSync(path.join(dir, 'data'));
    await new Promise(ok => bambuddy.listen(0, '127.0.0.1', ok));
    put('ann/kitchen/Jar v1.FCStd', 'box 10 20 30');
    put('ann/kitchen/Jar v2.FCStd', 'box 11 22 33');
    put('ann/kitchen/Jar v2.md', 'Print it <b>slowly</b>.');
    put('ann/kitchen/Jar v2.stl', 'x');
    put('ann/kitchen/Ladle.FCStd', 'box 90 9 9');
    put('ann/clips/v2.FCStd', 'box 5 5 5');
    put('ann/clips/Broken.FCStd', 'BAD');
    put('ann/clips/Sketch.FCStd', 'SKETCH');
    put('ann/clips/<img src=x onerror=alert(1)>.FCStd', 'box 6 6 6');
    put('ann/clips/Hook v1.FCStd', 'box 1 2 3');
    put('ann/clips/Hook v1.sync-conflict-20260101-101010-ABCDEFG.FCStd', 'box 1 2 4');
    for (let i = 10; i < 160; i++) put(`ann/many/Zone ${i}.FCStd`, `box ${i} 10 10`);
    await start('ann');
    await until(async () => (await api('designs?limit=500')).designs.filter(d => !/waiting|running/.test(d.current.conversion.status)).length === 157, 120);
    await tag('Jar', 'home', 'food');
    await tag('Ladle', 'home', 'food');
    await tag('Hook', 'home');
    browser = await chromium.launch({channel: 'chrome', args: ['--use-angle=swiftshader', '--enable-unsafe-swiftshader']});
  });
  after(async () => { await browser?.close(); if (server) await stop(); bambuddy.closeAllConnections(); bambuddy.close(); fs.rmSync(dir, {recursive: true, force: true}); });
  beforeEach(async () => {
    Object.assign(prints, {hold: null, broken: false, forget: false, folders: kitchen}); // as one that failed may have left them
    page = await browser.newPage({acceptDownloads: true});
    problems = [];
    page.on('pageerror', e => problems.push(e.message));
    page.on('dialog', d => d.accept());
    page.on('console', m => { if (m.type() === 'error' && !/Failed to load resource/.test(m.text())) problems.push(m.text()); });
  });
  afterEach(async () => { await page.close(); assert.deepEqual(problems, []); });

  test('narrow by two tags and a word, then go back', async () => {
    await page.goto(base);
    await page.locator('#tags button', {hasText: 'home'}).click();
    await sees('#count', /^3\sdesigns$/);
    await page.locator('#tags button', {hasText: 'food'}).click();
    await sees('#count', /^2\sdesigns$/);
    await page.keyboard.press('/');
    await page.keyboard.type('ladle', {delay: 60});
    await sees('#count', /^1\sdesign$/);
    assert.deepEqual(await cards(), ['Ladle']);
    const bookmark = page.url();
    await page.goBack();
    await sees('#count', /^2\sdesigns$/);
    assert.equal(await page.inputValue('#q'), '');
    await page.goBack();
    await sees('#count', /^3\sdesigns$/);
    await page.goto(bookmark);
    await sees('#count', /^1\sdesign$/);
    await page.locator('#tags button', {hasText: 'untagged'}).click();
    await sees('#none', 'No design matches.');
    await page.getByRole('button', {name: 'Show all'}).click();
    await sees('#count', /^157\sdesigns$/);
  });

  test('all designs come while scrolling', async () => {
    await page.goto(base);
    await sees('#count', /^157\sdesigns$/);
    await until(async () => { await page.evaluate(() => scrollTo(0, 1e6)); return await page.locator('.c').count() === 157; });
  });

  test('older versions have a 3D view, notes and exports', async () => {
    await open('Jar');
    await sees('#t-text', '11.0 × 22.0 × 33.0 mm');
    await page.getByRole('button', {name: 'Show v1 in 3D'}).click();
    await sees('#t-text', '10.0 × 20.0 × 30.0 mm');
    assert.equal(await page.textContent('#t-version'), 'v1');
    await page.getByText('Notes: Jar v2.md').click();
    await sees('pre', 'Print it <b>slowly</b>.');
    assert.equal(await page.locator('.v a', {hasText: 'Jar v2.stl'}).count(), 1);
    await page.keyboard.press('Escape');
    await until(() => !page.url().includes('design='));
    assert.equal(await page.locator('dialog[open]').count(), 0);
    await page.goForward();
    await sees('#d-name', 'Jar');
    await page.goBack();
    await until(async () => await page.locator('dialog[open]').count() === 0);
  });

  test('names are text, and every state is explained', async () => {
    await open('<img src=x onerror=alert(1)>', '/?folder=clips');
    assert.equal(await page.textContent('#d-name'), '<img src=x onerror=alert(1)>');
    assert.equal(await page.locator('img[src="x"]').count(), 0);
    assert.ok((await (await page.goto(base + '/?folder=clips')).text()).length);
    await sees('.c', 'Nothing to show: only sketches');
    await sees('.c', 'FreeCAD could not open or convert this design.');
    await sees('.c b', /^clips$/); // the design without a name
    await open('Broken', '/?folder=clips');
    await page.getByText('Details').click();
    await sees('pre', 'Said by FreeCAD <b>');
    await page.getByRole('button', {name: 'Try again'}).click();
    await sees('.v', 'FreeCAD could not open or convert this design.');
    await open('Hook', '/?folder=clips');
    await sees('#d-rest', 'Conflicting copies');
  });

  test('add and remove a tag', async () => {
    await open('Hook');
    await page.fill('#d-tag', 'Wall');
    await page.keyboard.press('Enter');
    await sees('#d-has', '#wall');
    assert.equal(await page.inputValue('#d-tag'), '');
    await sees('#tags button', 'wall');
    await page.fill('#d-tag', 'no way');
    await page.keyboard.press('Enter');
    await sees('#note', 'A tag is 1 to 50 letters');
    assert.equal(await page.inputValue('#d-tag'), 'no way');
    await page.getByRole('button', {name: 'Remove the tag wall'}).click();
    await until(async () => !(await page.textContent('#d-has')).includes('wall'));
  });

  test('with the session ended, a tag is not added', async () => {
    await open('Hook');
    await endSession();
    await page.fill('#d-tag', 'late');
    await page.keyboard.press('Enter');
    await sees('#note a', 'Sign in again');
    assert.ok(!(await page.textContent('#d-has')).includes('late'));
    assert.equal(await page.inputValue('#d-tag'), 'late');
  });

  test('without a session there is only the way in', async () => {
    await endSession();
    await page.goto(base + '/?tag=home');
    await sees('#none a', 'Sign in');
    assert.equal(await page.getAttribute('#none a', 'href'), '/login?next=' + encodeURIComponent('/?tag=home'));
    assert.equal(await page.isVisible('#controls'), false);
  });

  test('with the session ended, the file stays chosen', async () => {
    await page.goto(base);
    await page.click('#open-upload');
    await choose(['Late.FCStd', 'box 1 1 1']);
    await endSession();
    await page.click('#u-start');
    await sees('#u-list a', 'Sign in again');
    await sees('#u-list', 'Late.FCStd');
    await page.unroute('**/api/v1/**');
    await page.locator('#u-list button', {hasText: 'Try again'}).click();
    await sees('#u-list', 'Saved.');
    assert.equal(fs.readFileSync(path.join(library, 'ann/Late.FCStd'), 'utf8'), 'box 1 1 1');
  });

  test('upload, find and download a file with an odd name', async () => {
    const name = 'Tür #1 & 50%.FCStd';
    await page.goto(base);
    await page.click('#open-upload');
    await page.fill('#u-folder', 'house/front');
    await choose([name, 'box 7 8 9'], ['song.mp3', 'x']);
    await sees('#u-list', 'This kind of file can’t be uploaded.');
    await page.click('#u-start');
    await sees('#u-list', 'house/front/' + name);
    await sees('#u-list', 'Saved.');
    await page.locator('#upload [data-close]').click();
    await page.fill('#q', 'tür #1 & 50%');
    await page.locator('.c', {hasText: 'Tür #1 & 50%'}).dblclick({timeout: 40_000}); // it arrives by itself
    await sees('#t-text', '7.0 × 8.0 × 9.0 mm');
    const [download] = await Promise.all([page.waitForEvent('download'), page.locator('.v .button', {hasText: 'Download'}).click()]);
    assert.equal(fs.readFileSync(await download.path(), 'utf8'), 'box 7 8 9');
    assert.equal(download.suggestedFilename(), name);
  });

  test('a folder that only looks different is not made again', async () => {
    await page.goto(base);
    await page.click('#open-upload');
    assert.equal(await page.getAttribute('#u-folder', 'autocapitalize'), 'off'); // or a phone would write “Kitchen”
    await page.fill('#u-folder', 'KITCHEN');
    await choose(['Whisk.FCStd', 'box 9 1 1']);
    await page.click('#u-start');
    await sees('#u-list', 'kitchen/Whisk.FCStd');
    await sees('#u-list', 'Saved.');
    assert.ok(fs.existsSync(path.join(library, 'ann/kitchen/Whisk.FCStd')) && !fs.existsSync(path.join(library, 'ann/KITCHEN')));
    fs.rmSync(path.join(library, 'ann/kitchen/Whisk.FCStd'));
  });

  test('a taken name is never overwritten by itself', async () => {
    const there = path.join(library, 'ann/kitchen/Ladle.FCStd');
    await page.goto(base + '/?folder=kitchen');
    await page.click('#open-upload');
    assert.equal(await page.inputValue('#u-folder'), 'kitchen');
    await choose(['Ladle.FCStd', 'box 91 9 9']);
    await page.click('#u-start');
    await sees('#u-list', 'There is a file with this name already.');
    assert.equal(fs.readFileSync(there, 'utf8'), 'box 90 9 9');
    await page.getByRole('button', {name: 'Save as next version'}).click();
    await sees('#u-list', 'kitchen/Ladle v2.FCStd');
    assert.equal(fs.readFileSync(there, 'utf8'), 'box 90 9 9');
    await choose(['Ladle.FCStd', 'box 92 9 9']);
    await page.click('#u-start');
    await page.getByRole('button', {name: 'Replace the file there'}).click();
    await sees('#u-list', 'Replaced.');
    assert.equal(fs.readFileSync(there, 'utf8'), 'box 92 9 9');
    await page.locator('#upload [data-close]').click();
    await page.click('#open-account');
    await sees('#a-replaced', 'kitchen/Ladle.FCStd');
  });

  test('a change arrives without losing the place or typed text', async () => {
    await open('Jar');
    await page.getByRole('button', {name: 'Show v1 in 3D'}).click();
    await sees('#t-text', '10.0 × 20.0 × 30.0 mm');
    await page.locator('#d-tag').focus();
    await page.keyboard.type('half a t');
    // The page scrolls to the 3D view smoothly. That must be over, or it goes on after this.
    await page.evaluate(() => new Promise(ok => {
      const design = document.querySelector('#design');
      let last = -1, still = 0;
      const look = () => {
        still = design.scrollTop === last ? still + 1 : 0;
        last = design.scrollTop;
        still > 30 ? ok() : requestAnimationFrame(look);
      };
      look();
    }));
    await page.evaluate(() => { document.querySelector('#design').scrollTop = 90; });
    put('ann/kitchen/Jar v3.FCStd', 'box 12 24 36');
    await page.getByRole('button', {name: 'Show v3 in 3D'}).waitFor({timeout: 40_000});
    assert.equal(await page.textContent('#t-version'), 'v1');
    assert.equal(await page.inputValue('#d-tag'), 'half a t');
    assert.equal(await page.evaluate(() => document.activeElement.id), 'd-tag');
    assert.equal(await page.evaluate(() => document.querySelector('#design').scrollTop), 90);
  });

  test('a token is shown once', async () => {
    await page.goto(base);
    await page.click('#open-account');
    await page.fill('#a-token', 'plugin <i>');
    await page.getByRole('button', {name: 'Make a token'}).click();
    const secret = await page.locator('#a-secret input').inputValue();
    assert.match(secret, /^fcl_/);
    assert.equal((await fetch(base + '/api/v1/me', {headers: {Authorization: 'Bearer ' + secret}})).status, 200);
    await page.locator('#account [data-close]').click();
    await page.click('#open-account');
    await sees('#a-tokens', 'plugin <i>');
    assert.ok(!(await page.content()).includes(secret));
    await page.getByRole('button', {name: 'Delete the token plugin <i>'}).click();
    await sees('#a-tokens', 'You have no tokens.');
  });

  test('nothing scrolls sideways on a phone', async () => {
    await page.setViewportSize({width: 390, height: 800});
    const wide = selector => page.evaluate(s => { const e = document.querySelector(s); return e.scrollWidth - e.clientWidth; }, selector);
    await page.goto(base);
    await page.locator('.c').first().waitFor();
    assert.equal(await wide('html'), 0);
    await page.click('#open-account');
    assert.equal(await wide('#account'), 0);
    await page.locator('#account [data-close]').click();
    await page.click('#open-upload');
    assert.equal(await wide('#upload'), 0);
    await open('Jar');
    assert.equal(await wide('#design'), 0);
  });

  const askToShare = async () => {
    await page.fill('#d-tag', 'public');
    await page.keyboard.press('Enter');
    await page.locator('#sharing[open]').waitFor();
  };

  test('what the sharing dialog names is what it shares, whatever the address does', async () => {
    const ladle = await idOf('Ladle');
    await open('Hook');
    // An older entry of the history is another design, as after following a link.
    await page.evaluate(id => {
      const here = location.href;
      history.replaceState({}, '', '/?design=' + id);
      history.pushState({}, '', here);
    }, ladle);
    await askToShare();
    await sees('#s-title', 'Hook');
    await page.goBack();
    await sees('#d-name', 'Ladle');
    await page.evaluate(() => document.querySelector('#s-yes').click()); // even if it could be clicked still
    await page.waitForTimeout(500);
    assert.deepEqual(await areShared(), []);
    assert.equal(await page.locator('#sharing[open]').count(), 0);
  });

  test('a late answer changes only the design it is about', async () => {
    const ladle = await idOf('Ladle');
    await open('Hook');
    let go;
    const held = new Promise(ok => { go = ok; });
    await page.route('**/tags/slow', async r => { await held; await r.continue(); });
    await page.fill('#d-tag', 'slow');
    await page.keyboard.press('Enter');
    await page.evaluate(id => { history.pushState({}, '', '/?design=' + id); dispatchEvent(new PopStateEvent('popstate')); }, ladle);
    await sees('#d-name', 'Ladle');
    await sees('#d-has', '#home');
    go();
    await until(async () => (await api('designs?tag=slow')).total === 1);
    assert.ok(!(await page.textContent('#d-has')).includes('slow'));
    assert.deepEqual((await api('designs?tag=slow')).designs.map(d => d.name), ['Hook']);
    await fetch(`${base}/api/v1/designs/${await idOf('Hook')}/tags/slow`, {method: 'DELETE'});
  });

  // Each button must act on the design that is open, also if the one before had just the same button.
  const twoWays = async (first, second, act) => {
    await open(first);
    await page.keyboard.press('Escape');
    await until(async () => await page.locator('dialog[open]').count() === 0 && !page.url().includes('design='));
    await page.locator('.c', {has: page.getByText(second, {exact: true})}).dblclick();
    await sees('#d-name', second);
    await act();
    // And by the history, straight from one to the other.
    await page.goto(base + '/?design=' + await idOf(second));
    await page.evaluate(id => { history.pushState({}, '', '/?design=' + id); dispatchEvent(new PopStateEvent('popstate')); }, await idOf(first));
    await sees('#d-name', first);
    await page.locator('#d-versions .v').first().waitFor();
    await page.goBack();
    await sees('#d-name', second);
    await page.locator('#d-versions .v').first().waitFor();
  };
  const tagsOf = async name => (await api('designs/' + await idOf(name))).tags;

  for (const shared of ['same', 'public']) {
    test(`a tag that two designs have goes only from the open one: ${shared}`, async () => {
      await tag('Jar', shared);
      await tag('Ladle', shared);
      const remove = async () => {
        await page.getByRole('button', {name: `Remove the tag ${shared}`}).click();
        await until(async () => !(await tagsOf('Ladle')).includes(shared), 5);
        assert.ok((await tagsOf('Jar')).includes(shared));
      };
      await twoWays('Jar', 'Ladle', async () => { await remove(); await tag('Ladle', shared); });
      await remove();
      await fetch(`${base}/api/v1/designs/${await idOf('Jar')}/tags/${shared}`, {method: 'DELETE'});
    });
  }

  test('an old tag is added to the open design', async () => {
    put('ann/old/Before.FCStd', 'box 4 4 4');
    await until(() => idOf('Before'));
    await tag('Before', 'kept');
    fs.rmSync(path.join(library, 'ann/old/Before.FCStd'));
    await until(async () => !(await api('designs?limit=500')).designs.some(d => d.name === 'Before'));
    put('ann/old/After.FCStd', 'box 4 4 4');
    put('ann/old/Again.FCStd', 'box 4 4 4');
    await until(() => idOf('Again'));
    const add = async () => {
      await page.locator('#d-old button', {hasText: '#kept'}).click();
      await until(async () => (await tagsOf('Again')).includes('kept'), 5);
      assert.deepEqual(await tagsOf('After'), []);
      await until(() => page.evaluate(() => document.activeElement.id === 'd-tag'), 5); // its button is gone
    };
    await twoWays('After', 'Again', async () => {
      await add();
      await fetch(`${base}/api/v1/designs/${await idOf('Again')}/tags/kept`, {method: 'DELETE'});
    });
    await add();
  });

  test('a version is tried again in the open design', async () => {
    put('ann/clips/Wreck.FCStd', 'BAD');
    await until(async () => (await api('designs/' + await idOf('Wreck'))).current.conversion.status === 'failed');
    const wanted = (await api('designs/' + await idOf('Wreck'))).current.id, asked = [];
    page.on('request', r => { if (r.url().endsWith('/retry')) asked.push(r.url().split('/').at(-2)); });
    const again = () => page.getByRole('button', {name: 'Try again'}).click();
    await twoWays('Broken', 'Wreck', again);
    await again();
    await until(() => asked.length === 2, 5);
    assert.deepEqual(asked, [wanted, wanted]);
  });

  // hold lets requests wait until its result is called.
  const hold = async (url, method) => {
    let go, asked = 0;
    const held = new Promise(ok => { go = ok; });
    await page.route(url, async r => {
      if (method && r.request().method() !== method) return r.fallback();
      asked++;
      await held;
      await r.continue().catch(() => {}); // given up by now
    });
    return Object.assign(go, {asked: () => asked});
  };
  const jump = async id => page.evaluate(id => { history.pushState({}, '', '/?design=' + id); dispatchEvent(new PopStateEvent('popstate')); }, id);
  const unshare = async name => fetch(`${base}/api/v1/designs/${await idOf(name)}/tags/public`, {method: 'DELETE'});
  const confirmShare = () => page.locator('#s-yes').click();

  test('sharing says what else it lets others see', async () => {
    put('ann/desk/Desk v1.FCStd', design('box 9 9 9', 'parts/Leg.FCStd', 'parts/Lost.FCStd'));
    put('ann/desk/parts/Leg.FCStd', design('box 2 2 9'));
    await until(() => idOf('Leg'));
    await open('Desk');
    await askToShare();
    const text = await page.textContent('#s-list');
    for (const part of ['this file:', 'desk/Desk v1.FCStd', 'this linked part in the 3D view, even if private', 'desk/parts/Leg.FCStd', 'missing now. If they turn up',
      'desk/parts/Lost.FCStd', 'contains the paths of its linked parts',
      'code in it could give the files that it links to away', 'If one links to other files than these, others don’t see it']) assert.ok(text.includes(part), part);
    assert.ok(!text.includes('incomplete'));

    // The open list follows what happens, and says so.
    put('ann/desk/parts/Leg.FCStd', 'not a zip');
    put('ann/desk/Desk v1.stl', 'x');
    await sees('#s-list', 'this list may be incomplete', 20);
    await sees('#s-list', 'desk/Desk v1.stl');
    await sees('#s-list', 'This list has just changed.');
    assert.deepEqual(await areShared(), []);
    put('ann/desk/parts/Leg.FCStd', design('box 2 2 9'));
    await until(async () => !(await page.textContent('#s-list')).includes('incomplete'));
    await page.getByRole('button', {name: 'Don’t share'}).click();
  });

  test('nothing is shared that was not in the list', async () => {
    await open('Desk');
    await askToShare();
    let first = true;
    await page.route('**/tags/public', async r => {
      if (first) { // it turns up while the request is under way
        first = false;
        put('ann/desk/Desk v2.FCStd', design('box 9 9 9'));
        await until(async () => (await api('designs/' + await idOf('Desk'))).versions.length === 2);
      }
      await r.continue();
    });
    await confirmShare();
    await sees('#s-list', 'desk/Desk v2.FCStd');
    await sees('#s-list', 'This list has just changed.');
    assert.deepEqual(await areShared(), []);
    await confirmShare();
    await sees('#note', '“Desk” is shared now');
    assert.deepEqual(await areShared(), ['Desk']);
    await unshare('Desk');
  });

  test('a version with another link is hidden from others until its owner agrees', async () => {
    put('ann/shelf/Shelf v1.FCStd', design('box 9 9 9'));
    await until(() => idOf('Shelf'));
    await open('Shelf');
    await askToShare();
    await confirmShare();
    await sees('#d-versions', 'Others see this');
    put('ann/shelf/Shelf v2.FCStd', design('box 9 9 9', 'Peg <b>.FCStd'.replace(/[<>]/g, c => c === '<' ? '&lt;' : '&gt;')));
    await sees('#d-versions .v', 'links to files that you have not agreed to share: "shelf/Peg <b>.FCStd".', 20);
    assert.equal(await page.locator('#d-versions .v', {hasText: 'Others see this'}).count(), 1);
    put('ann/shelf/Shelf v2.3mf', 'made of v2');
    put('ann/shelf/Shelf v7.stl', 'made of any');
    await sees('#d-versions .v li', 'as this design has or had a version that they don\'t see', 20);
    await sees('#d-rest li', 'this was not in the list that you agreed to share.');
    assert.ok(!(await page.textContent('#design')).includes('elsewhere in your library'));
    await page.getByRole('button', {name: 'Remove the tag public'}).click();
    await until(async () => !(await areShared()).includes('Shelf'));
    await until(async () => !(await page.textContent('#d-versions')).includes('not agreed'));
    await askToShare();
    for (const name of ['Peg <b>.FCStd', 'Shelf v2.3mf', 'Shelf v7.stl']) await sees('#s-list', 'shelf/' + name);
    await confirmShare();
    await until(async () => await page.locator('#d-versions .v', {hasText: 'Others see this'}).count() === 2);
    await unshare('Shelf');
  });

  test('while it is being shared, nothing can be taken back', async () => {
    await open('Hook');
    await askToShare();
    const go = await hold('**/tags/public', 'PUT');
    await confirmShare();
    await sees('#s-yes', 'Sharing…');
    assert.ok(await page.isDisabled('#s-yes') && await page.isDisabled('#s-no'));
    await page.keyboard.press('Escape');
    await page.mouse.click(3, 3);
    assert.equal(await page.locator('#sharing[open]').count(), 1);
    // Another design's dialog is open when the answer comes.
    await jump(await idOf('Ladle'));
    await sees('#d-name', 'Ladle');
    await page.locator('#d-versions .v').first().waitFor();
    await askToShare();
    await sees('#s-title', 'Ladle');
    assert.ok(await page.isEnabled('#s-yes') && await page.isEnabled('#s-no'));
    go();
    await sees('#note', '“Hook” is shared now');
    assert.equal(await page.locator('#sharing[open]').count(), 1);
    assert.deepEqual(await areShared(), ['Hook']);
    await unshare('Hook');
  });

  test('a share that fails says so', async () => {
    await open('Hook');
    await askToShare();
    await page.route('**/tags/public', r => r.fulfill({status: 500, contentType: 'application/json', body: '{"error":"internal","message":"The disk is full."}'}));
    await confirmShare();
    await sees('#note', '“Hook” was not shared. The disk is full.');
    assert.ok(await page.isEnabled('#s-yes') && await page.isEnabled('#s-no'));
    await page.unroute('**/tags/public');
    await page.route('**/tags/public', r => r.abort());
    await confirmShare();
    await sees('#note', 'may be shared now');
    assert.deepEqual(await areShared(), []);
  });

  test('a click right after closing opens the other design', async () => {
    const ladle = await idOf('Ladle');
    await open('Hook');
    await page.evaluate(id => {
      document.querySelector('#design').addEventListener('close', () => document.querySelector(`.c[data-id="${id}"]`).dispatchEvent(new MouseEvent('dblclick', {bubbles: true})), {once: true});
      document.querySelector('#design').close();
    }, ladle);
    await sees('#d-name', 'Ladle');
    await page.waitForTimeout(500);
    assert.equal(await page.textContent('#d-name'), 'Ladle');
    assert.ok(page.url().includes(ladle));
    await page.goBack();
    await until(async () => await page.locator('dialog[open]').count() === 0 && !page.url().includes('design='), 5);
  });

  test('cards of an earlier search do not mix in', async () => {
    await page.goto(base);
    await page.locator('.c').nth(99).waitFor();
    const search = await hold('**/designs?*q=ladle*'), more = await hold(/designs\?.*cursor=./);
    await page.fill('#q', 'ladle');
    await until(() => search.asked());
    await page.evaluate(() => scrollTo(0, 1e6));
    await page.waitForTimeout(300);
    search();
    await sees('#count', /^1\sdesign$/);
    more();
    await page.waitForTimeout(400);
    assert.deepEqual(await cards(), ['Ladle']);
  });

  test('long names do not scroll a design sideways', async () => {
    const long = c => c.repeat(110);
    put(`ann/${long('f')}/${long('g')}/${long('d')}.FCStd`, 'box 3 3 3');
    put(`ann/${long('f')}/${long('g')}/${long('d')}.md`, 'x');
    put(`ann/${long('f')}/${long('g')}/${long('d')}.stl`, 'x');
    await until(() => idOf(long('d')));
    for (const width of [390, 1200]) {
      await page.setViewportSize({width, height: 800});
      await page.goto(base + '/?design=' + await idOf(long('d')));
      await sees('.v summary', 'Notes');
      assert.equal(await page.evaluate(() => { const e = document.querySelector('#design'); return e.scrollWidth - e.clientWidth; }), 0);
    }
  });

  test('the focus stays near a tag that is removed', async () => {
    await tag('Hook', 'wall');
    await open('Hook');
    const focused = () => page.evaluate(() => document.activeElement.ariaLabel);
    await page.getByRole('button', {name: 'Remove the tag home'}).focus();
    await page.keyboard.press('Enter');
    await until(async () => !(await page.textContent('#d-has')).includes('home'));
    assert.equal(await focused(), 'Remove the tag wall');
    await page.keyboard.press('Enter');
    await until(async () => !(await page.textContent('#d-has')).includes('wall'));
    assert.equal(await focused(), 'Add a tag');
    await tag('Hook', 'home');
  });

  test('without WebGL it says so once', async () => {
    await page.addInitScript(() => { HTMLCanvasElement.prototype.getContext = () => null; });
    let asked = 0;
    page.on('request', r => { if (r.url().endsWith('/mesh')) asked++; });
    await open('Jar');
    await sees('#t-text', 'This browser can’t show 3D');
    for (const t of ['one', 'two']) {
      await tag('Jar', t);
      await sees('#d-has', '#' + t);
      await fetch(`${base}/api/v1/designs/${await idOf('Jar')}/tags/${t}`, {method: 'DELETE'});
    }
    await until(async () => !(await page.textContent('#d-has')).includes('two'));
    assert.equal(await page.locator('#three canvas').count(), 0);
    assert.equal(asked, 0);
  });

  test('a 3D view that makes no sense is refused, once', async () => {
    let asked = 0;
    await page.route('**/mesh', r => { asked++; return r.fulfill({body: Buffer.from([1, 0, 0, 0, 255, 255, 255, 0, 1, 2, 3])}); });
    await open('Jar');
    await sees('#t-text', 'The 3D view of this version can’t be read.');
    await tag('Jar', 'one');
    await sees('#d-has', '#one');
    assert.equal(asked, 1);
    await fetch(`${base}/api/v1/designs/${await idOf('Jar')}/tags/one`, {method: 'DELETE'});
  });

  test('names can not disguise themselves', async () => {
    put('ann/odd/Good \u202eLTS.FCStd', 'box 3 3 3');
    put('ann/odd/\u200b\u2800.FCStd', 'box 3 3 3');
    put('ann/\u3164/v2.FCStd', 'box 3 3 3');
    await until(async () => (await api('designs?folder=' + encodeURIComponent('\u3164'))).total === 1 && (await api('designs?folder=odd')).total === 2);
    await page.goto(base + '/?folder=odd');
    await sees('.c b', 'Good ⟨U+202E⟩LTS');
    assert.equal((await cards()).filter(n => /[\p{L}\p{N}]/u.test(n)).length, 2); // the other has the name of its folder or file
    await page.locator('.c', {hasText: 'Good'}).dblclick();
    await sees('.v .f', 'Good ⟨U+202E⟩LTS.FCStd');
    assert.ok(!(await page.evaluate(() => document.body.textContent)).includes('\u202e'));
    assert.equal(await page.evaluate(() => getComputedStyle(document.querySelector('#d-about bdi')).unicodeBidi), 'isolate');
    await page.goto(base + '/?folder=' + encodeURIComponent('\u3164'));
    await sees('.c b', /^v2\.FCStd$/);
  });

  test('signed out, an upload says why it can not be', async () => {
    await open('Hook');
    await endSession();
    await page.fill('#d-tag', 'late');
    await page.keyboard.press('Enter');
    await sees('#note a', 'Sign in again');
    await page.keyboard.press('Escape');
    await until(async () => await page.locator('dialog[open]').count() === 0);
    assert.equal(await page.isVisible('#note'), false);
    await page.click('#open-upload');
    await sees('#note a', 'Sign in again');
    await page.locator('#note button').click();
    await page.evaluate(() => {
      const files = new DataTransfer();
      files.items.add(new File(['x'], 'A.FCStd'));
      document.body.dispatchEvent(new DragEvent('drop', {dataTransfer: files, bubbles: true, cancelable: true}));
    });
    await sees('#note a', 'Sign in again');
  });

  test('back from a card leads to the search that found it', async () => {
    await page.goto(base + '/?sort=name');
    await page.locator('.c', {has: page.getByText('Ladle', {exact: true})}).waitFor();
    await page.evaluate(id => {
      const q = document.querySelector('#q');
      q.value = 'ladle';
      q.dispatchEvent(new Event('input'));
      document.querySelector(`.c[data-id="${id}"]`).dispatchEvent(new MouseEvent('dblclick', {bubbles: true}));
    }, await idOf('Ladle'));
    await sees('#d-name', 'Ladle');
    await page.goBack();
    await sees('#count', /^1\sdesign$/);
    assert.equal(await page.inputValue('#q'), 'ladle');
    await page.goBack();
    await until(async () => await page.inputValue('#q') === '', 5);
  });

  test('an answer that makes no sense ends an upload', async () => {
    await page.goto(base);
    await page.click('#open-upload');
    await choose(['Sense.stl', 'x']);
    await page.route('**/files?*', r => r.fulfill({status: 200, contentType: 'text/html', body: '<p>Welcome'}));
    await page.click('#u-start');
    await sees('#u-list .w', 'can’t be read');
    await sees('#u-list button', 'Try again');
  });

  test('a running upload stays when the dialog is opened again', async () => {
    await page.goto(base);
    await page.click('#open-upload');
    await choose(['Ladle.FCStd', 'box 93 9 9']);
    await page.fill('#u-folder', 'kitchen');
    await page.click('#u-start');
    await page.getByRole('button', {name: 'Save as next version'}).waitFor();
    const go = await hold('**/files?*', 'PUT');
    await page.getByRole('button', {name: 'Save as next version'}).click();
    await page.locator('#upload [data-close]').click();
    await page.click('#open-upload');
    await sees('#u-list', 'Sending…');
    go();
    await sees('#u-list', 'Saved.');
  });

  test('any file in the way can be replaced knowingly', async () => {
    put('ann/kitchen/Alone.stl', 'one');
    await page.goto(base);
    await page.click('#open-upload');
    await page.fill('#u-folder', 'kitchen');
    await choose(['alone.STL', 'two']);
    await page.click('#u-start');
    await page.getByRole('button', {name: 'Replace the file there'}).waitFor(); // the answer is there
    await sees('#u-list', /“kitchen\/Alone\.stl”/);
    put('ann/kitchen/Alone.stl', 'three'); // and what is there now has not been seen
    await page.getByRole('button', {name: 'Replace the file there'}).click();
    await sees('#u-list', 'no longer the one to be replaced');
    assert.equal(fs.readFileSync(path.join(library, 'ann/kitchen/Alone.stl'), 'utf8'), 'three');
    await page.getByRole('button', {name: 'Replace the file there'}).click();
    await sees('#u-list', 'Replaced.');
    assert.equal(fs.readFileSync(path.join(library, 'ann/kitchen/Alone.stl'), 'utf8'), 'two');
  });

  test('two clicks make one token, and its secret is always shown', async () => {
    await page.goto(base);
    await page.click('#open-account');
    await page.fill('#a-token', 'twice');
    await page.evaluate(() => { const f = document.querySelector('#a-new'); f.requestSubmit(); f.requestSubmit(); });
    await page.locator('#a-secret input').waitFor();
    await page.waitForTimeout(300);
    assert.equal((await api('tokens')).tokens.length, 1);
    await page.getByRole('button', {name: 'Delete the token twice'}).click();
    await sees('#a-tokens', 'You have no tokens.');

    const go = await hold('**/tokens', 'POST');
    await page.fill('#a-token', 'unseen');
    await page.getByRole('button', {name: 'Make a token'}).click();
    await until(() => go.asked());
    await page.locator('#account [data-close]').click();
    go();
    await page.locator('#account[open]').waitFor();
    assert.match(await page.locator('#a-secret input').inputValue(), /^fcl_/);
    await page.getByRole('button', {name: 'Delete the token unseen'}).click();
    await sees('#a-tokens', 'You have no tokens.');
  });

  test('cards count exports, and a changed part gives another picture', async () => {
    put('ann/desk/Desk v3.FCStd', design('box 9 9 8', 'parts/Leg.FCStd'));
    await until(async () => (await api('designs/' + await idOf('Desk'))).current.conversion.status === 'ready');
    await page.goto(base + '/?q=desk');
    const card = page.locator('.c', {hasText: 'Desk'});
    await sees('.c', /1\sexport/);
    const picture = () => card.locator('img').getAttribute('src');
    const before = await picture();
    put('ann/desk/parts/Leg.FCStd', design('box 3 3 9'));
    await until(async () => await picture() !== before);
    // The same after a reload, which knows nothing of how it was before.
    const after = await picture();
    await page.reload();
    assert.equal(await picture(), after);
  });

  test('a replaced file whose name is not known is explained', async () => {
    await page.route('**/replaced?*', r => r.fulfill({json: {files: [{id: 'x', path: 'kitchen/unknown name', time: '2026-01-02T03:04:05Z', size: 5}], next: ''}}));
    await page.goto(base);
    await page.click('#open-account');
    await sees('#a-replaced', 'only its folder is known');
  });

  test('a held Enter key removes one tag', async () => {
    await tag('Hook', 'one', 'two', 'three');
    await open('Hook');
    await page.getByRole('button', {name: 'Remove the tag one'}).focus();
    await page.keyboard.down('Enter');
    for (let i = 0; i < 10; i++) {
      await page.waitForTimeout(80);
      await page.keyboard.down('Enter'); // again without an "up": a repeated key
    }
    await page.keyboard.up('Enter');
    assert.deepEqual(await tagsOf('Hook'), ['home', 'three', 'two']);
    for (const t of ['two', 'three']) await fetch(`${base}/api/v1/designs/${await idOf('Hook')}/tags/${t}`, {method: 'DELETE'});
  });

  test('"public" entered twice asks once', async () => {
    await open('Hook');
    const list = await hold('**/sharing'), share = await hold('**/tags/public', 'PUT');
    await page.fill('#d-tag', 'public');
    await page.keyboard.press('Enter');
    await until(list.asked);
    await page.keyboard.press('Enter');
    await page.waitForTimeout(200);
    assert.equal(list.asked(), 1);
    list();
    await confirmShare();
    await until(share.asked);
    assert.equal(await page.locator('#s-yes').isDisabled(), true);
    share();
    await sees('#note', 'is shared now');
    await unshare('Hook');
  });

  test('a 3D view that goes away while it loads is no error', async () => {
    put('ann/exports/Fading.FCStd', 'box 4 5 6');
    await until(async () => (await api('designs/' + await idOf('Fading'))).current.conversion.status === 'ready');
    const mesh = await hold('**/mesh');
    await open('Fading');
    await until(mesh.asked);
    put('ann/exports/Fading.FCStd', 'BAD');
    await sees('#t-text', 'No 3D view.', 40);
    mesh();
    await page.waitForTimeout(500);
    assert.equal(await page.textContent('#t-text'), 'No 3D view. FreeCAD could not open or convert this design.');
  });

  test('the list goes on after a change while more of it loads', async () => {
    await page.goto(base);
    await until(async () => await page.locator('.c').count() === 100);
    const more = await hold(url => url.pathname.endsWith('/designs') && url.searchParams.get('cursor'));
    await page.evaluate(() => scrollTo(0, 1e6));
    await until(more.asked);
    const before = await page.textContent('#count');
    put('ann/exports/Newcomer.FCStd', 'box 4 4 7');
    await until(async () => await page.textContent('#count') !== before);
    await page.waitForTimeout(300); // it has seen the end of the new list, too early
    more();
    await until(async () => await page.locator('.c').count() > 150, 5);
  });

  // A design of several bodies, open with its export dialog.
  const several = 'box 8 8 8 bodies Pot,-Lid,~Knob,-~Spare,@Leg';
  const makeable = async (name, text = several) => {
    put(`ann/exports/${name} v1.FCStd`, text);
    await until(async () => (await api('designs/' + await idOf(name))).current.conversion.status === 'ready');
    await open(name);
    await page.getByRole('button', {name: 'Export 3MF'}).click();
    await page.locator('#export .bodies li').first().waitFor();
  };
  const boxes = () => page.locator('.bodies li').evaluateAll(all => all.map(li => [li.textContent.trim(), li.querySelector('input').checked]));
  const download = () => page.locator('#export').getByRole('button', {name: 'Download', exact: true});
  const sendIt = () => page.getByRole('button', {name: 'Send to Bambuddy'});
  const setKey = async key => fetch(base + '/api/v1/bambuddy/key', {method: 'PUT', body: JSON.stringify({key})}).then(r => assert.equal(r.status, 204));
  const dropKey = () => fetch(base + '/api/v1/bambuddy/key', {method: 'DELETE'});
  const posts = () => {
    const list = [];
    page.on('request', r => { if (r.method() === 'POST' && r.url().endsWith('/3mf')) list.push(r.postDataJSON()); });
    return list;
  };

  test('a 3MF has the bodies that are ticked', async () => {
    await makeable('Crate');
    assert.deepEqual(await boxes(), [['Pot <i>', true], ['Lid <i> hidden in FreeCAD', true], ['Knob <i>', true], ['Spare <i> hidden in FreeCAD', false], ['Leg <i> linked part', true]]);
    assert.ok((await page.textContent('#e-body')).includes('Bambu Studio sets each body on the plate by itself'));
    const save = async () => {
      const [file] = await Promise.all([page.waitForEvent('download'), download().click()]);
      assert.equal(file.suggestedFilename(), 'Crate v1.3mf');
      await sees('#e-body [role=status]', '“Crate v1.3mf” is ready.');
      return fs.readFileSync(await file.path(), 'utf8').match(/3mf of (\S+)/)[1];
    };
    assert.equal(await save(), 'Pot,Lid,Knob,Leg');
    await page.getByLabel('Lid').uncheck();
    await page.getByLabel('Spare').check();
    assert.equal(await save(), 'Pot,Knob,Spare,Leg');
    await page.getByRole('button', {name: 'None'}).click();
    await sees('#e-body', 'Choose at least one body.');
    assert.equal(await download().isDisabled(), true);
  });

  test('a list that has changed is shown before anything is made', async () => {
    await makeable('Chest');
    await page.getByLabel('Pot').uncheck();
    const asked = posts();
    // The page learns of it only from the refusal.
    put('ann/exports/Chest v1.FCStd', 'box 8 8 9 bodies Pot,Shelf');
    await until(async () => (await api(`files/${(await api('designs/' + await idOf('Chest'))).current.id}/3mf`)).bodies.length === 2);
    assert.equal((await boxes()).length, 5);
    await download().click();
    await sees('#e-body', 'This version has just changed, so nothing was made. This is its list now');
    assert.equal(await download().isDisabled(), true);
    assert.deepEqual(await boxes(), [['Pot <i>', true], ['Shelf <i>', true]]);
    const [file] = await Promise.all([page.waitForEvent('download'), download().click()]);
    assert.ok(fs.readFileSync(await file.path(), 'utf8').includes('3mf of Pot,Shelf'));
    assert.deepEqual(asked.map(a => a.bodies), [['Lid', 'Knob', 'Leg'], ['Pot', 'Shelf']]);
    assert.notEqual(asked[0].bodies_id, asked[1].bodies_id);
  });

  test('a 3MF that FreeCAD can not make says why', async () => {
    await makeable('Bent', 'box 1 1 1 NO3MF bodies Pot');
    await download().click();
    await sees('#e-body [role=status]', '“Bent v1.3mf” was not made.');
    await page.locator('#e-body summary').click();
    await sees('#e-body pre', 'Said by FreeCAD <b>');
    assert.equal(await download().isDisabled(), false);
  });

  test('the Bambuddy key is set, replaced and deleted, and never shown', async () => {
    await makeable('Kettle');
    assert.equal(await sendIt().isVisible(), false);
    await page.getByRole('button', {name: 'Set up Bambuddy'}).click();
    await sees('#a-bambuddy', 'You have not saved a key.');
    const save = async key => { await page.fill('#a-bambuddy input', key); await page.keyboard.press('Enter'); };
    await save('bb_wrong');
    await sees('#a-bambuddy', 'could not be tried. Bambuddy refused the API key.');
    await sees('#a-bambuddy', 'Your key is saved. It is not shown again.');
    await page.getByRole('button', {name: 'Replace the key'}).waitFor();
    await save('bb_good');
    await sees('#a-bambuddy', 'Bambuddy accepts it');
    assert.equal(await page.inputValue('#a-bambuddy input'), '');
    assert.ok(!(await page.content()).includes('bb_good'));
    await page.locator('#account [data-close]').click();
    await until(() => sendIt().isEnabled(), 10);
    await page.keyboard.press('Escape');
    await page.keyboard.press('Escape');
    await page.click('#open-account');
    await page.getByRole('button', {name: 'Delete the key'}).click();
    await sees('#a-bambuddy', 'The key is deleted here.');
    await sees('#a-bambuddy', 'You have not saved a key.');
    assert.equal((await api('bambuddy')).key, false);
  });

  test('a 3MF goes to a folder in Bambuddy, once', async () => {
    await setKey('bb_good');
    prints.got = [];
    let go;
    prints.hold = new Promise(ok => { go = ok; });
    await makeable('Teapot');
    const asked = posts();
    await chooseFolder(folderField(), 'Kitchen/Lids <b>');
    await sees('#e-body', 'If you send the same file again, Bambuddy keeps both copies.');
    await sendIt().dblclick();
    await page.keyboard.down('Enter');
    await sees('#e-body', 'Sending it to Bambuddy…');
    // Closed and opened again, it still can't be sent twice.
    await page.keyboard.press('Escape');
    await page.getByRole('button', {name: 'Export 3MF'}).click();
    await page.locator('#export .bodies li').first().waitFor();
    await until(async () => await folderField().inputValue() === '(no folder)');
    assert.equal(await sendIt().isDisabled(), true);
    assert.equal(await download().isDisabled(), true);
    assert.equal(await page.locator('#export .bodies input:enabled, #export [role=combobox]:enabled').count(), 0); // it is made as chosen before
    go();
    await sees('#e-body', '“Teapot v1.3mf” is in Bambuddy now, in the folder “Kitchen/Lids <b>”.');
    assert.equal(await sendIt().isEnabled(), true);
    await sendIt().focus();
    await page.keyboard.down('Enter'); // held all the time
    await page.keyboard.up('Enter');
    assert.equal(asked.length, 1);
    assert.deepEqual(prints.got.map(g => g.url), ['/api/v1/library/files?folder_id=8']);
    assert.ok(prints.got[0].text.includes('3mf of Pot,Lid,Knob,Leg'));
    prints.hold = null;
    await dropKey();
  });

  test('the default folder is chosen at first, and never another in its place', async () => {
    await setKey('bb_good');
    const inAccount = () => page.getByRole('combobox', {name: 'Default folder'}), inExport = folderField, wait = async select => until(() => select().isEnabled(), 10);
    const chosen = field => field().inputValue();
    const setDefault = async folder => {
      await page.goto(base);
      await page.click('#open-account');
      await wait(inAccount);
      await chooseFolder(inAccount(), folder);
      await sees('#a-bambuddy [role=status]', 'The default folder is saved.');
    };
    const again = async () => {
      await open('Mug');
      await page.getByRole('button', {name: 'Export 3MF'}).click();
      await page.locator('#export .bodies li').first().waitFor();
      await wait(inExport);
    };
    const send = async () => {
      prints.got = [];
      await sendIt().click();
      await sees('#e-body [role=status]', 'is in Bambuddy now');
      return prints.got.map(g => g.url.split('?')[1] ?? '');
    };
    await makeable('Mug', 'box 3 3 3 bodies Cup');
    await wait(inExport);
    assert.equal(await chosen(inExport), '(no folder)');
    await setDefault('Kitchen/Lids <b>');
    await again();
    assert.equal(await chosen(inExport), 'Kitchen/Lids <b>');
    assert.deepEqual(await send(), ['folder_id=8']);

    // Another choice is for one file.
    await chooseFolder(inExport(), 'Kitchen');
    assert.deepEqual(await send(), ['folder_id=7']);
    await page.keyboard.press('Escape');
    await page.getByRole('button', {name: 'Export 3MF'}).click();
    await wait(inExport);
    assert.equal(await chosen(inExport), 'Kitchen/Lids <b>');

    // It is the same folder with another name, also after a new start and without the key meanwhile.
    prints.folders = [{id: 8, name: 'Covers', children: []}, {id: 9, name: 'Lids <b>', children: []}];
    await dropKey();
    await setKey('bb_good');
    await stop();
    await start('ann');
    await until(async () => (await api('designs/' + await idOf('Mug'))).current.conversion.status === 'ready');
    await again();
    assert.equal(await chosen(inExport), 'Covers');

    // Without an answer about folders it is still the one, and stays saved.
    prints.folders = null;
    await again();
    await sees('#e-body', 'The folders can’t be shown.');
    assert.equal(await chosen(inExport), 'Kitchen/Lids <b>');
    assert.deepEqual(await send(), ['folder_id=8']);
    await page.goto(base);
    await page.click('#open-account');
    await sees('#a-bambuddy', 'The folders can’t be shown.');
    assert.equal(await chosen(inAccount), 'Kitchen/Lids <b>');
    assert.equal(await inAccount().isDisabled(), true);

    // It is gone, or can't be written to: the person has to choose.
    for (const folders of [[{id: 9, name: 'Other', children: []}], [{id: 8, name: 'Lids <b>', can_write: false, children: []}, {id: 9, name: 'Other', children: []}]]) {
      prints.folders = folders;
      await again();
      await sees('#e-body', 'Your default folder “Kitchen/Lids <b>” is no longer there, or you can’t add files to it.');
      assert.equal(await sendIt().isDisabled(), true);
      assert.equal(await download().isEnabled(), true);
      await chooseFolder(inExport(), '(no folder)');
      assert.deepEqual(await send(), ['']);
      await chooseFolder(inExport(), 'Other');
      assert.deepEqual(await send(), ['folder_id=9']);
    }
    // It goes while the window is open.
    prints.folders = kitchen;
    await again();
    await page.route('**/jobs/*', r => r.fulfill({json: {state: 'failed', error: 'bambuddy_folder', message: 'Bambuddy does not have this folder any more'}}));
    prints.folders = [];
    await sendIt().click();
    await sees('#e-body', 'was not sent. Bambuddy does not have this folder any more.');
    await sees('#e-body', 'Your default folder “Kitchen/Lids <b>” is no longer there');
    assert.equal(await sendIt().isDisabled(), true);
    await page.unroute('**/jobs/*');

    // In the account it can be chosen anew, or not be saved.
    await page.goto(base);
    await page.click('#open-account');
    await sees('#a-bambuddy', 'Your default folder “Kitchen/Lids <b>” is no longer there');
    prints.folders = kitchen;
    await setDefault('Kitchen');
    assert.equal(await page.locator('#a-bambuddy p', {hasText: 'is no longer there'}).count(), 0);
    await inAccount().click();
    await page.keyboard.type('kit');
    await sees('#a-bambuddy', 'Choose one from the list.');
    await page.keyboard.press('Escape');
    await page.route('**/bambuddy/folder', r => r.fulfill({status: 500, contentType: 'application/json', body: '{"error":"internal","message":"The disk is full."}'}));
    await chooseFolder(inAccount(), '(no folder)');
    await sees('#note', 'The disk is full.');
    assert.equal(await chosen(inAccount), 'Kitchen');
    await page.unroute('**/bambuddy/folder');
    await setDefault('(no folder)');
    assert.equal((await api('bambuddy')).folder, null);
    await dropKey();
  });

  test('typing filters the folders, and text alone is not a choice', async () => {
    const folder = (id, name, ...children) => ({id, name, children});
    prints.folders = [folder(1, 'Kitchen', folder(2, 'Lids <b>'), folder(3, 'Hooks')), folder(4, 'Garage', folder(5, 'Hooks')), folder(6, 'Notes'), ...Array.from({length: 40}, (_, i) => folder(100 + i, 'Box ' + i))];
    await setKey('bb_good');
    await makeable('Funnel', 'box 3 3 3 bodies Cup');
    const field = folderField(), options = () => page.locator('.options:popover-open [role=option]').allTextContents(), value = () => field.inputValue();
    const marked = () => page.locator('.options:popover-open [aria-selected=true]').allTextContents(), key = name => page.keyboard.press(name);
    const send = async () => {
      prints.got = [];
      await sendIt().click();
      await sees('#e-body [role=status]', 'is in Bambuddy now');
      await until(() => sendIt().isEnabled(), 10);
      return prints.got.map(g => g.url.split('?')[1] ?? '');
    };
    await until(() => sendIt().isEnabled(), 10);
    assert.deepEqual(await options(), []); // not before it is asked for
    await field.click();
    assert.equal((await options()).length, 47);
    assert.deepEqual(await marked(), ['(no folder)']);

    // Any part of the path, whatever the case. What is typed takes the place of what was there.
    await page.keyboard.type('hOOk');
    assert.deepEqual((await options()).sort(), ['Garage/Hooks', 'Kitchen/Hooks']);
    if (process.env.SHOTS) await page.screenshot({path: path.join(process.env.SHOTS, 'picker.png')});
    await page.keyboard.type('s');
    const second = (await options())[1];
    await key('ArrowDown');
    assert.deepEqual(await marked(), [second]);
    await key('Enter');
    assert.equal(await value(), second);
    assert.deepEqual(await options(), []);
    const ids = {'Kitchen/Hooks': 3, 'Garage/Hooks': 5};
    assert.deepEqual(await send(), ['folder_id=' + ids[second]]);

    // "No folder" is there too, but a real one is first.
    await field.click();
    await page.keyboard.type('no');
    assert.deepEqual(await options(), ['Notes', '(no folder)']);

    // Text that is not chosen sends nothing, least of all to the folder before.
    prints.got = [];
    const at = await sendIt().boundingBox();
    assert.equal(await sendIt().isDisabled(), true);
    await page.mouse.click(at.x + 5, at.y + 5);
    await sees('#e-body', 'Choose one from the list.');
    assert.deepEqual([await options(), await value(), await sendIt().isDisabled(), prints.got], [[], 'no', true, []]);
    await field.click();
    assert.deepEqual(await options(), ['Notes', '(no folder)']); // it goes on where it was
    await field.fill('nothing like it');
    assert.equal(await page.locator('.options:popover-open').textContent(), 'Nothing matches.');
    const hint = page.locator('#' + await field.getAttribute('aria-describedby'));
    assert.deepEqual([await hint.getAttribute('aria-live'), await hint.textContent()], ['polite', 'Nothing matches. Choose one from the list.']);
    await key('Enter');
    assert.equal(await sendIt().isDisabled(), true);

    // Escape goes back to the choice, and only the next one closes the dialog.
    await key('Escape');
    assert.deepEqual([await value(), await options(), await page.locator('#export').isVisible(), await sendIt().isEnabled()], [second, [], true, true]);
    await key('Escape');
    assert.equal(await page.locator('#export').isVisible(), false);

    // In the account, text alone is not saved.
    await page.goto(base);
    await page.click('#open-account');
    const inAccount = page.getByRole('combobox', {name: 'Default folder'});
    await until(() => inAccount.isEnabled(), 10);
    await inAccount.click();
    await page.keyboard.type('lids');
    assert.deepEqual(await options(), ['Kitchen/Lids <b>']);
    await key('Tab');
    assert.equal((await api('bambuddy')).folder, null);
    await inAccount.press('Enter');
    await key('Enter');
    await sees('#a-bambuddy [role=status]', 'The default folder is saved.');
    assert.equal((await api('bambuddy')).folder.id, 2);

    // On a phone the list stays on the screen.
    await page.setViewportSize({width: 390, height: 600});
    await inAccount.click();
    const r = await page.locator('.options:popover-open').boundingBox();
    assert.ok(r.x >= 0 && r.y >= 0 && r.x + r.width <= 390 && r.y + r.height <= 600, JSON.stringify(r));
    if (process.env.SHOTS) await page.screenshot({path: path.join(process.env.SHOTS, 'picker-phone.png')});
    await key('Escape');
    await page.setViewportSize({width: 1280, height: 720});

    // Tab takes what the arrow keys came to, as a list does.
    await inAccount.click();
    await page.keyboard.type('hooks');
    await key('ArrowDown');
    const arrowed = (await marked())[0];
    await key('Tab');
    await until(async () => (await api('bambuddy')).folder?.id === ids[arrowed], 10);
    await chooseFolder(inAccount, '(no folder)');
    await sees('#a-bambuddy [role=status]', 'The default folder is saved.');
    prints.folders = kitchen;
    await dropKey();
  });

  test('files that were sent before are removed from Bambuddy if they are ticked, once the new one is there', async () => {
    await setKey('bb_good');
    const lines = () => page.locator('#export .sent li').evaluateAll(all => all.map(li => [li.textContent.trim(), li.querySelector('input').checked, li.querySelector('input').disabled]));
    const ticks = async () => (await lines()).map(l => l[1]), ready = () => until(() => sendIt().isEnabled(), 10), today = new Date().toLocaleDateString('sv');
    const box = name => page.locator('#export .sent li', {hasText: name}).locator('input'), setting = () => page.getByLabel('Remove older versions');
    const status = '#e-body [role=status]', shot = async name => process.env.SHOTS && await page.screenshot({path: path.join(process.env.SHOTS, name + '.png')});
    const again = async version => {
      await open('Flask');
      await page.locator('#d-versions .v', {hasText: `Flask ${version}.FCStd`}).getByRole('button', {name: 'Export 3MF'}).click();
      await page.locator('#export .bodies li').first().waitFor();
      await ready();
    };
    const send = async () => {
      prints.gone = [];
      await sendIt().click();
      await sees(status, 'is in Bambuddy now');
      await ready();
      return page.textContent(status);
    };
    await makeable('Flask', 'box 3 3 3 bodies Cup');
    await ready();
    assert.deepEqual(await lines(), []);
    await chooseFolder(folderField(), 'Kitchen/Lids <b>');
    const first = prints.next;
    await send();
    put('ann/exports/Flask v2.FCStd', 'box 4 4 4 bodies Cup');
    await until(async () => { const {current} = await api('designs/' + await idOf('Flask')); return current.version === 'v2' && current.conversion.status === 'ready'; });

    // Nothing can be sent while the list of what was sent is on its way.
    const release = await hold('**/sent');
    await open('Flask');
    await page.locator('#d-versions .v', {hasText: 'Flask v2.FCStd'}).getByRole('button', {name: 'Export 3MF'}).click();
    await until(async () => release.asked() > 0, 10);
    await page.locator('#export .bodies li').first().waitFor();
    assert.equal(await sendIt().isDisabled(), true);
    release();
    await ready();
    await page.unroute('**/sent');

    // Without the setting nothing is ticked, and nothing goes.
    await again('v2');
    assert.deepEqual(await lines(), [[`Flask v1.3mf Kitchen/Lids <b> · sent ${today}`, false, false]]);
    const asked = posts();
    assert.ok(!(await send()).includes('trash'));
    assert.deepEqual([prints.gone, 'remove' in asked[0]], [[], false]);
    assert.deepEqual(await lines(), [[`Flask v2.3mf sent ${today} · the same version`, false, false], [`Flask v1.3mf Kitchen/Lids <b> · sent ${today}`, false, false]]);

    await page.goto(base);
    await page.click('#open-account');
    await sees('#a-bambuddy', 'It needs “Manage Library” and “Read Status” there.');
    assert.equal(await setting().isChecked(), false);
    await setting().check();
    await sees('#a-bambuddy [role=status]', 'Older versions will be ticked for removal.');
    await shot('setting');
    await page.route('**/bambuddy/remove-older', r => r.fulfill({status: 500, contentType: 'application/json', body: '{"error":"internal","message":"The disk is full."}'}));
    await setting().click();
    await sees('#note', 'The disk is full.');
    assert.equal(await setting().isChecked(), true);

    // Only an older one is ticked: not the same version, and never a newer one.
    await again('v1');
    assert.deepEqual(await ticks(), [false, false]);
    assert.match((await lines())[0][0], /a newer version/);
    await again('v2');
    assert.deepEqual(await ticks(), [false, true]);
    await shot('sent');
    // What was unticked by hand stays so when the list is loaded again.
    await box('v1').uncheck();
    await page.evaluate(() => document.querySelector('#open-account').click());
    await setting().waitFor();
    await Promise.all([page.waitForResponse(/\/sent$/), page.locator('#account [data-close]').click()]);
    await ready();
    assert.deepEqual(await ticks(), [false, false]);

    // It has changed there: it is not ticked, and what can't go can't be ticked.
    Object.assign(prints.files.get(first), {filename: 'Mine <i>.3mf', folder_id: 7});
    await again('v2');
    assert.deepEqual((await lines())[1], [`Mine <i>.3mf Kitchen · sent ${today} · moved since then · it was “Flask v1.3mf” when you sent it`, false, false]);
    const hash = prints.files.get(first).file_hash;
    prints.files.get(first).file_hash = 'x';
    await page.setViewportSize({width: 390, height: 800});
    await again('v2');
    assert.deepEqual((await lines())[1].slice(1), [false, true]);
    await sees('#export .sent', 'It can’t be removed from here. Its content is not what was sent any more.');
    await page.locator('#export .sent').scrollIntoViewIfNeeded();
    await shot('sent-phone');
    await page.setViewportSize({width: 1280, height: 720});
    prints.files.get(first).file_hash = hash;

    // It changes after the person has seen it.
    await again('v2');
    await box('Mine').check();
    prints.files.get(first).filename = 'Mine again.3mf';
    assert.match(await send(), /is in Bambuddy now\. Not removed: “Mine <i>.3mf”\. It has changed in Bambuddy since you saw it\./);
    assert.deepEqual(prints.gone, []);

    // A send that fails removes nothing.
    await box('Mine again').check();
    prints.broken = true;
    await sendIt().click();
    await sees(status, 'Nothing was removed.');
    prints.broken = false;
    assert.deepEqual(prints.gone, []);
    // Otherwise it goes, but only once the new file is there.
    await ready();
    assert.equal(await box('Mine again').isChecked(), true);
    let go;
    prints.hold = new Promise(ok => { go = ok; });
    await sendIt().click();
    await sees('#e-body', 'Sending it to Bambuddy…');
    assert.equal(await page.locator('#export .sent input:enabled').count(), 0);
    assert.deepEqual(prints.gone, []);
    prints.hold = null;
    go();
    await sees(status, 'Moved to Bambuddy’s trash: “Mine again.3mf”.');
    assert.deepEqual(prints.gone, [first]);
    await ready();
    await shot('removed');
    assert.ok((await lines()).every(l => l[0].startsWith('Flask v2.3mf')));

    // Each end of a removal has its own words, and so has an arrival that can't be confirmed.
    while (await page.locator('#export .sent li').count() < 4) await send();
    const ids = (await api(`files/${(await api('designs/' + await idOf('Flask'))).current.id}/sent`)).sent.map(f => f.id);
    for (const b of await page.locator('#export .sent input').all()) await b.check();
    await page.route('**/jobs/*', r => r.fulfill({json: {state: 'done', name: 'Flask v2.3mf', removals: ['trashed', 'deleted', 'unknown', 'kept'].map((state, i) => ({id: ids[i], state, reason: i ? `Reason ${i}.` : ''}))}}));
    await sendIt().click();
    await sees(status, 'is in Bambuddy now. Moved to Bambuddy’s trash: “Flask v2.3mf”. Removed for good: “Flask v2.3mf”. Reason 1. It is not known whether “Flask v2.3mf” was removed. Reason 2. Not removed: “Flask v2.3mf”. Reason 3.');
    await page.unroute('**/jobs/*');
    await ready();
    prints.gone = [];
    prints.forget = true;
    await page.locator('#export .sent input').first().check();
    await sendIt().click();
    await sees(status, 'Bambuddy says that it has “Flask v2.3mf”. That could not be confirmed: Bambuddy has no such file. So look there. Nothing was removed');
    await shot('unconfirmed');
    assert.deepEqual(prints.gone, []);
    prints.forget = false;

    // Without the list nothing is removed, but a file can be sent.
    await page.route('**/sent', r => r.fulfill({status: 502, contentType: 'application/json', body: '{"error":"bambuddy_failed","message":"No answer."}'}));
    await again('v2');
    await sees('#e-body', 'What you have sent before can’t be shown, so nothing will be removed. No answer.');
    await page.unroute('**/sent');
    await page.locator('#export').getByRole('button', {name: 'Try again'}).click();
    await page.locator('#export .sent li').first().waitFor();
    await dropKey();
    await fetch(base + '/api/v1/bambuddy/remove-older', {method: 'DELETE'});
  });

  test('after an uncertain end it says to look in Bambuddy first', async () => {
    await setKey('bb_good');
    prints.broken = true;
    await makeable('Vase');
    await sendIt().click();
    await sees('#e-body', 'The file may have arrived all the same, so look in Bambuddy before you send it again.');
    assert.ok(!(await page.textContent('#e-body')).includes('was not sent'));
    prints.broken = false;
    const look = async () => {
      await sendIt().click();
      await sees('#e-body', 'It may have arrived in Bambuddy all the same, so look there before you send it again.');
      await until(() => sendIt().isEnabled()); // once it knows again what is in Bambuddy
    };
    // The answer that it has begun does not arrive.
    await page.route('**/3mf', r => r.request().method() === 'POST' ? r.abort() : r.fallback());
    await look();
    await page.unroute('**/3mf');
    // It is forgotten, as after a new start of the server; and before that the server can't be reached for a while.
    let lost = 0;
    await page.route('**/jobs/*', r => ++lost < 3 ? r.abort() : r.fulfill({status: 404, contentType: 'application/json', body: '{"error":"not_found","message":"No."}'}));
    await sendIt().click();
    await sees('#e-body', 'The server can’t be reached. Trying again…');
    assert.equal(await sendIt().isDisabled(), true);
    await sees('#e-body', 'It may have arrived in Bambuddy all the same');
    await page.unroute('**/jobs/*');
    // A refusal is certain.
    await setKey('bb_wrong');
    await sendIt().click();
    await sees('#e-body [role=status]', '“Vase v1.3mf” was not sent. Bambuddy refused the API key.');
    assert.ok(!(await page.textContent('#e-body [role=status]')).includes('may have arrived'));
    assert.equal(await page.locator('#account[open]').count(), 0);
    await dropKey();
  });

  test('what came of a job is there when its window is opened again', async () => {
    await makeable('Bucket');
    const held = await hold('**/jobs/*');
    await download().click();
    await until(held.asked);
    const asked = [];
    page.on('dialog', d => asked.push(d.type()));
    await page.evaluate(() => setTimeout(() => location.reload(), 0)).catch(() => {}); // the browser asks first, as something is being made
    await until(() => asked.includes('beforeunload'), 5);
    held();

    await makeable('Bucket');
    let lost = 0;
    await page.route('**/jobs/*', r => ++lost < 3 ? r.fulfill({status: 503, contentType: 'application/json', body: '{"error":"no_database","message":"No."}'}) : r.fallback());
    await download().click();
    await sees('#e-body', 'Trying again…');
    await page.keyboard.press('Escape');
    await sees('#note', '“Bucket v1.3mf” is ready.');
    await page.getByRole('button', {name: 'Export 3MF'}).click();
    await sees('#e-body [role=status]', '“Bucket v1.3mf” is ready.');
    const [file] = await Promise.all([page.waitForEvent('download'), page.locator('#e-body').getByRole('link', {name: 'Save it'}).click()]);
    assert.ok(fs.readFileSync(await file.path(), 'utf8').includes('3mf of Pot'));

    // Another failure ends it.
    await page.unroute('**/jobs/*');
    await page.route('**/jobs/*', r => r.fulfill({status: 500, contentType: 'application/json', body: '{"error":"internal","message":"The server failed."}'}));
    await download().click();
    await sees('#e-body [role=status]', 'The server failed.');
    assert.equal(await download().isEnabled(), true);
  });

  test('closing the account window while a key is tried', async () => {
    await page.goto(base);
    const saving = await hold('**/bambuddy/key', 'PUT');
    await page.click('#open-account');
    await page.locator('#a-bambuddy input').fill('bb_good');
    await page.getByRole('button', {name: 'Save the key'}).click();
    await until(saving.asked);
    const state = await hold('**/api/v1/bambuddy', 'GET');
    saving();
    await until(state.asked);
    await page.keyboard.press('Escape');
    const told = page.waitForResponse('**/api/v1/bambuddy');
    state();
    await told;
    await page.waitForTimeout(300); // an error in the page fails this test
    await dropKey();
  });

  test('a job goes on when another design is opened, and says so there', async () => {
    await setKey('bb_good');
    prints.got = [];
    await makeable('Bowl');
    await makeable('Plate', 'box 3 3 3 bodies Rim');
    let go;
    prints.hold = new Promise(ok => { go = ok; });
    await sendIt().click();
    await sees('#e-body', 'Sending it to Bambuddy…');
    await jump(await idOf('Bowl'));
    await sees('#d-name', 'Bowl');
    assert.equal(await page.locator('#export[open]').count(), 0);
    await page.getByRole('button', {name: 'Export 3MF'}).click();
    await sees('#export .bodies', 'Pot');
    await until(() => sendIt().isEnabled(), 5); // for this one nothing runs
    assert.equal(await page.textContent('#e-body [role=status]'), '');
    go();
    await sees('#note', '“Plate v1.3mf” is in Bambuddy now.');
    assert.equal(await page.textContent('#e-body [role=status]'), '');
    assert.equal(prints.got.length, 1);
    prints.hold = null;

    // A download does not begin by itself then.
    const held = await hold('**/jobs/*'), files = [];
    page.on('download', d => files.push(d));
    await download().click();
    await until(held.asked);
    await jump(await idOf('Plate'));
    await sees('#d-name', 'Plate');
    held();
    await sees('#note', '“Bowl v1.3mf” is ready.');
    assert.equal(files.length, 0);
    const [file] = await Promise.all([page.waitForEvent('download'), page.locator('#note a').click()]);
    assert.equal(file.suggestedFilename(), 'Bowl v1.3mf');
    await dropKey();
  });

  // The last, as the server starts again for somebody else.
  test('public asks first, and others can only look', async () => {
    await open('Jar');
    await page.fill('#d-tag', 'public');
    await page.keyboard.press('Enter');
    await sees('#s-list', 'kitchen/Jar v1.FCStd');
    await page.getByRole('button', {name: 'Don’t share'}).click();
    assert.ok(!(await api('designs?tag=public')).total);
    // Asked again at once: a busy browser can take the keys before it tells the page that the window has closed.
    await page.fill('#d-tag', 'public');
    await page.keyboard.press('Enter');
    await sees('#s-list', 'kitchen/Jar v1.FCStd');
    await page.evaluate(() => {
      document.getElementById('s-no').click();
      document.getElementById('d-tag').value = 'public';
      document.getElementById('d-add').requestSubmit();
    });
    await page.getByRole('button', {name: 'Share with everybody'}).click();
    await sees('.v', 'Others see this');
    await sees('#d-public', 'Everybody who can sign in sees what is marked here');
    // The same content as elsewhere is not shared by itself.
    put('ann/kitchen/Jar v4.FCStd', 'box 10 10 10');
    await sees('.v', 'Others see this');
    await page.locator('.v', {hasText: 'Jar v4.FCStd'}).waitFor({timeout: 40_000});
    await sees('.v', 'Only you see this, as it was elsewhere in your library before.');
    await tag('Crate', 'public');
    await page.close();
    await stop();
    await start('bob', false);
    page = await browser.newPage();
    await page.goto(base);
    await sees('#none', 'You have no designs yet.');
    await page.getByRole('button', {name: 'Shared with me'}).click();
    await page.locator('.c', {hasText: 'by ann'}).filter({hasText: 'Jar'}).click();
    await sees('#d-about', 'shared by ann');
    await sees('#t-text', 'mm');
    assert.equal(await page.isVisible('#d-add'), false);
    assert.equal(await page.locator('#d-has button').count(), 0);
    assert.equal(await page.locator('.v', {hasText: 'Jar v4'}).count(), 0);
  });

  test('others get a 3MF without the names of linked parts', async () => {
    await open('Crate', '/?scope=shared');
    await page.getByRole('button', {name: 'Export 3MF'}).click();
    await sees('.bodies', 'Linked part 5');
    assert.ok(!(await page.textContent('#export')).includes('Leg'));
    assert.equal(await sendIt().isVisible(), false);
    const [file] = await Promise.all([page.waitForEvent('download'), download().click()]);
    assert.ok(fs.readFileSync(await file.path(), 'utf8').includes('3mf of Pot,Lid,Knob,Part 5'));
    await page.keyboard.press('Escape');
    await page.keyboard.press('Escape');
    await page.click('#open-account');
    await sees('#a-bambuddy', 'Sending to Bambuddy is off here, as whoever runs this server has not set --bambuddy-url.');
    assert.equal(await page.locator('#a-bambuddy input').count(), 0);
  });
}
