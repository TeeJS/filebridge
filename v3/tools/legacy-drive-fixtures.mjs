// Execute only the pure legacy Drive planner against disposable fixtures.
// Never import server.js: importing that module arms the live scheduler.
import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import crypto from 'node:crypto';
import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';

const require = createRequire(import.meta.url);
const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const drive = require(path.join(root, 'drive.js'));
const fixtureFile = path.join(root, 'v3/testdata/drive/plan-pilot.json');
const suite = JSON.parse(await fs.readFile(fixtureFile, 'utf8'));
JSON.parse(await fs.readFile(path.join(root, 'v3/testdata/web/pure-cases.json'), 'utf8'));
const baseTime = Date.parse(suite.baseTime);
const md5 = (content) => crypto.createHash('md5').update(content).digest('hex');
const folderMime = 'application/vnd.google-apps.folder';
const shortcutMime = 'application/vnd.google-apps.shortcut';
const sorted = (items, key = 'rel') => [...items].sort((a, b) => a[key] < b[key] ? -1 : a[key] > b[key] ? 1 : 0);

function metadata(entry) {
  const value = {
    id: entry.id,
    name: entry.name,
    mimeType: entry.folder ? folderMime : entry.mimeType || 'application/octet-stream',
    modifiedTime: new Date(baseTime + (entry.mtimeOffsetMs || 0)).toISOString(),
  };
  if (Object.hasOwn(entry, 'content')) {
    value.size = String(Buffer.byteLength(entry.content));
    if (!entry.noMd5) value.md5Checksum = md5(entry.content);
  }
  if (entry.shortcutTarget) value.shortcutDetails = { targetId: entry.shortcutTarget };
  return value;
}

function fakeDrive(fixture) {
  const meta = new Map([['root', metadata({ id: 'root', name: 'Root', folder: true })]]);
  for (const children of Object.values(fixture.drive.folders)) {
    for (const item of children) meta.set(item.id, metadata(item));
  }
  for (const [id, item] of Object.entries(fixture.drive.meta || {})) meta.set(id, metadata({ id, ...item }));
  const transient = structuredClone(fixture.drive.transient || []);
  const listed = new Set();
  let downloads = 0;
  const fetchImpl = async (input) => {
    const url = new URL(input);
    const tail = url.pathname.replace('/drive/v3/files', '');
    if (url.searchParams.has('alt')) {
      downloads += 1;
      throw new Error('fixture planner must not download content');
    }
    if (tail) {
      const id = decodeURIComponent(tail.slice(1));
      return Response.json(meta.get(id) || { error: 'missing metadata' }, { status: meta.has(id) ? 200 : 404 });
    }
    const match = /^'([^']+)' in parents/.exec(url.searchParams.get('q') || '');
    assert.ok(match, 'unexpected fixture query');
    const id = match[1];
    listed.add(id);
    const failure = transient.find((entry) => entry.call === 'list' && entry.folder === id && entry.times > 0);
    if (failure) {
      failure.times -= 1;
      return new Response(failure.body, { status: failure.status });
    }
    const all = fixture.drive.folders[id];
    if (!all) return Response.json({ error: 'fixture listing denied' }, { status: 404 });
    // Force real page traversal even when the mock listing is small.
    const start = Number(url.searchParams.get('pageToken') || 0);
    const files = all.slice(start, start + 2).map(metadata);
    return Response.json({ files, ...(start + 2 < all.length ? { nextPageToken: String(start + 2) } : {}) });
  };
  return { deps: { getToken: async () => 'not-a-real-token', fetchImpl }, listed, downloads: () => downloads };
}

function errorKind(message) {
  if (/no checksum/i.test(message)) return 'no-checksum';
  return 'list-failed';
}
function skipKind(note) {
  if (/another item of this name/i.test(note)) return 'collision';
  if (/shortcut/i.test(note)) return 'shortcut';
  return 'native';
}

const failures = [];
for (const fixture of suite.fixtures) {
  const temporary = await fs.mkdtemp(path.join(os.tmpdir(), 'filebridge3-drive-fixture-'));
  try {
    const mock = fakeDrive(fixture);
    const job = { folderId: 'root', dest: temporary, compare: { mode: 'changed', time: true, size: true }, ...fixture.job };
    const expected = fixture.expected;
    let rootName;
    if (expected.rootName || job.subfolderFromSource) rootName = await drive.folderName(mock.deps, job.folderId);
    if (job.subfolderFromSource) job.dest = path.join(temporary, rootName);
    await fs.mkdir(job.dest, { recursive: true });
    for (const file of fixture.dest) {
      const target = path.resolve(job.dest, file.rel);
      assert.ok(target.startsWith(path.resolve(temporary) + path.sep), 'fixture path escaped temporary root');
      await fs.mkdir(path.dirname(target), { recursive: true });
      await fs.writeFile(target, file.content);
      const stamp = new Date(baseTime + (file.mtimeOffsetMs || 0));
      await fs.utimes(target, stamp, stamp);
    }
    let actual;
    try {
      const plan = await drive.planDrive(job, mock.deps);
      actual = {
        copies: sorted(plan.actions.filter((a) => a.op === 'copy').map(({ rel, driveId, reason }) => ({ rel, driveId, reason }))),
        unchanged: plan.unchanged,
        filtered: plan.filtered,
        skips: sorted(plan.nativeSkipped.map((a) => ({ path: a.path, kind: skipKind(a.note) })), 'path'),
        errors: sorted(plan.errors.map((e) => ({ path: e.path, kind: errorKind(e.error) })), 'path'),
      };
    } catch (error) {
      if (expected.planError && /file, not a folder/i.test(error.message)) actual = { planError: 'not-a-folder' };
      else throw error;
    }
    const wanted = structuredClone(expected);
    for (const key of ['rootName', 'destSubfolder', 'downloadsDuringPlan', 'foldersNotListed']) delete wanted[key];
    if (wanted.copies) wanted.copies = sorted(wanted.copies);
    if (wanted.skips) wanted.skips = sorted(wanted.skips, 'path');
    if (wanted.errors) wanted.errors = sorted(wanted.errors, 'path');
    assert.deepEqual(actual, wanted);
    if (expected.rootName) assert.equal(rootName, expected.rootName);
    if (expected.destSubfolder) assert.equal(path.basename(job.dest), expected.destSubfolder);
    assert.equal(mock.downloads(), expected.downloadsDuringPlan || 0);
    for (const name of expected.foldersNotListed || []) assert.equal(mock.listed.has(name), false);
    process.stdout.write(`PASS ${fixture.id}: ${fixture.name}\n`);
  } catch (error) {
    failures.push(fixture.id);
    process.stderr.write(`FAIL ${fixture.id}: ${error.stack}\n`);
  } finally {
    // This is the exact temporary directory just returned by mkdtemp, never a
    // source/destination supplied by a job or an installed FileBridge path.
    assert.ok(path.resolve(temporary).startsWith(path.resolve(os.tmpdir()) + path.sep + 'filebridge3-drive-fixture-'));
    await fs.rm(temporary, { recursive: true, force: true });
  }
}
if (require.cache[path.join(root, 'server.js')]) throw new Error('forbidden scheduler import');
process.stdout.write(`${suite.fixtures.length - failures.length}/${suite.fixtures.length} legacy fixture cases passed; web JSON parsed.\n`);
process.exitCode = failures.length ? 1 : 0;
