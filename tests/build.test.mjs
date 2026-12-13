// Copyright (C) 2026 LIghtJUNction. AGPL-3.0-or-later.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtemp, mkdir, readFile, rm, symlink, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { build } from '../scripts/build.mjs';

const author = { id: 'a'.repeat(64), name: '开发者' };
const revision = 'b'.repeat(40);
const id = number => `00000000-0000-4000-8000-${String(number).padStart(12, '0')}`;
const config = {
  title: '项目讨论',
  description: '交流使用经验与实现细节。',
  base_url: 'https://community.example/project/',
  write_url: 'https://accounts.example/forum/write',
};

async function fixture(t) {
  const root = await mkdtemp(path.join(os.tmpdir(), 'gitforum-static-'));
  t.after(() => rm(root, { recursive: true, force: true }));
  await writeFile(path.join(root, 'forum.config.json'), JSON.stringify(config));
  return root;
}

async function put(root, name, value) {
  const filename = path.join(root, name);
  await mkdir(path.dirname(filename), { recursive: true });
  await writeFile(filename, value);
  return filename;
}

async function post(root, number, changes = {}, body = '正文中的 **Markdown**。') {
  const metadata = { schema: 1, id: id(number), author, created_at: '2026-12-08T00:00:00Z', title: `讨论 ${number}`, ...changes };
  return put(root, `content/posts/${id(number)}.md`, `---\n${JSON.stringify(metadata)}\n---\n${body}\n`);
}

async function comment(root, postNumber, number, changes = {}, body = '这是一条评论。') {
  const metadata = { schema: 1, id: id(number), author, created_at: '2026-12-08T01:00:00.123456789Z', post_id: id(postNumber), ...changes };
  return put(root, `content/comments/${id(postNumber)}/${id(number)}.md`, `---\n${JSON.stringify(metadata)}\n---\n${body}\n`);
}

async function like(root, postNumber, authorID = author.id, liked = true) {
  const record = { schema: 1, post_id: id(postNumber), author_id: authorID, liked };
  return put(root, `content/likes/${id(postNumber)}/${authorID}.json`, JSON.stringify(record));
}

test('publishes bounded public JSON with Markdown, names and counts', async t => {
  const root = await fixture(t);
  await post(root, 1);
  for (let index = 2; index <= 22; index += 1) await comment(root, 1, index);
  await like(root, 1);
  await build({ root, revision });
  const json = async name => JSON.parse(await readFile(path.join(root, 'dist', name), 'utf8'));
  const { posts } = await json('index.json');
  assert.equal(posts[0].author, author.name);
  assert.equal(posts[0].comment_count, 21);
  assert.equal(posts[0].likes, 1);
  assert.equal(posts[0].body, undefined);
  assert.equal(posts[0].commit_sha, undefined);
  const detail = await json(`posts/${id(1)}/index.json`);
  assert.equal(detail.body, '正文中的 **Markdown**。\n');
  assert.equal(detail.comments.length, 20);
  assert.equal(detail.comment_pages, 2);
  const rest = await json(`posts/${id(1)}/comments/2.json`);
  assert.deepEqual(rest.comments.map(comment => comment.id), [id(22)]);
  assert.equal(JSON.stringify(detail).includes(author.id), false);
});

test('lists open, closed, completed and duplicate posts without publishing moderation metadata', async t => {
  const root = await fixture(t);
  await post(root, 1);
  await post(root, 2, { status: 'closed' });
  await post(root, 3, { status: 'completed', moderated_at: '2026-12-08T01:00:00.123456789Z', moderated_by: 'f'.repeat(64) });
  await post(root, 4, { status: 'duplicate', duplicate_of: id(3) });
  await post(root, 5, { status: 'duplicate' });
  await comment(root, 3, 6);
  await build({ root, revision });
  const json = async name => JSON.parse(await readFile(path.join(root, 'dist', name), 'utf8'));
  const { posts } = await json('index.json');
  assert.deepEqual(posts.map(p => p.status), ['open', 'closed', 'completed', 'duplicate', 'duplicate']);
  assert.equal(posts[3].duplicate_of, id(3));
  assert.equal(posts[4].duplicate_of, undefined);
  for (const item of posts) {
    const detail = await json(`posts/${item.id}/index.json`);
    assert.equal(detail.status, item.status);
    assert.equal(detail.duplicate_of, item.duplicate_of);
    for (const record of [detail, item]) {
      assert.equal(record.moderated_at, undefined);
      assert.equal(record.moderated_by, undefined);
    }
  }
  assert.equal(posts[2].comment_count, 1);
});

test('removes deleted posts, replies, reactions and duplicate links before pagination on rebuild', async t => {
  const root = await fixture(t);
  await post(root, 1, { status: 'duplicate', duplicate_of: id(2) });
  for (let n = 2; n <= 21; n++) {
    await post(root, n);
    await comment(root, 2, n);
  }
  await comment(root, 2, 22);
  await like(root, 2);
  await build({ root, revision });
  await post(root, 2, { status: 'deleted', title: '[deleted]' }, '[deleted]');
  const result = await build({ root, revision });
  assert.deepEqual(result, { schema: 1, revision, mode: 'revision', posts: 20, comments: 0, likes: 0, pages: 21 });
  const read = name => readFile(path.join(root, 'dist', name), 'utf8');
  const page = JSON.parse(await read('index.json'));
  assert.equal(page.pages, 1);
  assert.equal(page.posts.length, 20);
  assert.equal(page.posts.some(p => p.id === id(2)), false);
  assert.equal(page.posts[0].status, 'duplicate');
  assert.equal(page.posts[0].duplicate_of, undefined);
  assert.equal(JSON.parse(await read(`posts/${id(1)}/index.json`)).duplicate_of, undefined);
  for (const name of ['page/2/index.json', `posts/${id(2)}/index.json`, `posts/${id(2)}/comments/2.json`]) {
    await assert.rejects(read(name), { code: 'ENOENT' });
  }
});

test('publishes Markdown as data and preserves source content', async t => {
  const root = await fixture(t);
  const source = await post(root, 1, { title: '<b>Title</b>' }, '<script>alert(1)</script>');
  const original = await readFile(source);
  const result = await build({ root, revision });
  assert.deepEqual(result, { schema: 1, revision, mode: 'revision', posts: 1, comments: 0, likes: 0, pages: 2 });
  assert.deepEqual(await readFile(source), original);
  const detail = JSON.parse(await readFile(path.join(root, 'dist/posts', id(1), 'index.json')));
  assert.equal(detail.title, '<b>Title</b>');
  assert.equal(detail.body, '<script>alert(1)</script>\n');
  await assert.rejects(readFile(path.join(root, 'dist/index.html')), { code: 'ENOENT' });
});

test('paginates 41 posts without repeating or skipping a post', async t => {
  const root = await fixture(t);
  for (let number = 1; number <= 41; number += 1) {
    await post(root, number, { created_at: `2026-12-08T00:00:${String(number).padStart(2, '0')}Z` });
  }
  await build({ root, revision });
  const pages = await Promise.all(['index.json', 'page/2/index.json', 'page/3/index.json'].map(async name => JSON.parse(await readFile(path.join(root, 'dist', name), 'utf8'))));
  assert.deepEqual(pages.map(page => page.posts.length), [20, 20, 1]);
  const found = pages.flatMap(page => page.posts.map(post => post.id));
  assert.equal(new Set(found).size, 41);
  assert.equal(found[0], id(41));
  assert.equal(found.at(-1), id(1));
  assert.deepEqual(pages.map(({ page, pages }) => [page, pages]), [[1, 3], [2, 3], [3, 3]]);
});

test('builds an honest empty state and labels exports without a revision as development', async t => {
  const root = await fixture(t);
  const previous = process.env.GITHUB_SHA;
  delete process.env.GITHUB_SHA;
  t.after(() => { if (previous !== undefined) process.env.GITHUB_SHA = previous; });
  const result = await build({ root });
  assert.equal(result.revision, null);
  assert.equal(result.mode, 'development');
  assert.equal(result.posts, 0);
  assert.deepEqual(JSON.parse(await readFile(path.join(root, 'dist/index.json'), 'utf8')), { schema: 1, page: 1, pages: 1, posts: [] });
});

test('rejects invalid metadata, IDs and UTC dates before replacing existing output', async t => {
  const cases = [
    { schema: 2 },
    { id: id(2) },
    { extra: true },
    { status: 'unknown' },
    { status: null },
    { status: 'duplicate', duplicate_of: id(1) },
    { status: 'duplicate', duplicate_of: id(2) },
    { status: 'duplicate', duplicate_of: 'abc' },
    { status: 'completed', duplicate_of: id(2) },
    { moderated_at: '2026-02-30T00:00:00Z' },
    { moderated_by: 'abc' },
    { created_at: '2026-02-30T00:00:00Z' },
    { created_at: '2026-12-08' },
    { author: { id: 'A'.repeat(64), name: '用户' } },
    { author: { ...author, name: '长'.repeat(81) } },
    { title: '长'.repeat(201) },
  ];
  for (const changes of cases) {
    const root = await fixture(t);
    await post(root, 1, changes);
    await put(root, 'dist/retained.txt', 'previous build');
    await assert.rejects(build({ root, revision }));
    assert.equal(await readFile(path.join(root, 'dist/retained.txt'), 'utf8'), 'previous build');
  }
});

test('rejects orphan comments, mismatched parents and invalid like ownership', async t => {
  const orphan = await fixture(t);
  await comment(orphan, 1, 2);
  await assert.rejects(build({ root: orphan, revision }), /unknown post/);
  const mismatched = await fixture(t);
  await post(mismatched, 1);
  await comment(mismatched, 1, 2, { post_id: id(3) });
  await assert.rejects(build({ root: mismatched, revision }), /another post/);
  await comment(mismatched, 1, 2, { status: 'deleted' });
  await assert.rejects(build({ root: mismatched, revision }), /invalid fields/);
  const invalidLike = await fixture(t);
  await post(invalidLike, 1);
  const filename = await like(invalidLike, 1);
  await writeFile(filename, JSON.stringify({ schema: 1, post_id: id(1), author_id: 'c'.repeat(64), liked: true }));
  await assert.rejects(build({ root: invalidLike, revision }), /invalid like record/);
});

test('enforces UTF-8 byte limits and rejects invalid UTF-8 or symlink content', async t => {
  const tooLarge = await fixture(t);
  await post(tooLarge, 1, {}, '中'.repeat(22_000));
  await assert.rejects(build({ root: tooLarge, revision }), /body/);
  const invalid = await fixture(t);
  const file = await post(invalid, 1);
  await writeFile(file, Buffer.from([0xff, 0xfe, 0xfd]));
  await assert.rejects(build({ root: invalid, revision }), /encoded data/);
  const linked = await fixture(t);
  await mkdir(path.join(linked, 'content/posts'), { recursive: true });
  await symlink(path.join(linked, 'forum.config.json'), path.join(linked, `content/posts/${id(1)}.md`));
  await assert.rejects(build({ root: linked, revision }), /invalid post filename/);
});

test('rejects unsafe configuration and fake commit identifiers', async t => {
  const root = await fixture(t);
  for (const value of ['javascript:alert(1)', 'http://community.example/', 'https://user:secret@community.example/', 'https://community.example/?token=secret']) {
    await writeFile(path.join(root, 'forum.config.json'), JSON.stringify({ ...config, base_url: value }));
    await assert.rejects(build({ root, revision }));
  }
  await writeFile(path.join(root, 'forum.config.json'), JSON.stringify(config));
  await assert.rejects(build({ root, revision: 'made-up' }), /full lowercase Git commit SHA/);
});

test('list, detail and paginated comments link to their own creation commits across edits and likes', async t => {
  const root = await fixture(t);
  const git = (...args) => execFileSync('git', ['-c', 'user.name=Forum Fixture', '-c', 'user.email=fixture@example.invalid',
    '-c', 'commit.gpgsign=false', ...args], { cwd: root, encoding: 'utf8' }).trim();
  const commit = message => {
    git('add', 'content');
    git('commit', '-qm', message);
    return git('rev-parse', 'HEAD');
  };
  git('init', '-q', '-b', 'main');
  await post(root, 1);
  const original = commit('Create post');
  for (let n = 2; n <= 21; n++) await comment(root, 1, n);
  const first = commit('First page of replies');
  await comment(root, 1, 22);
  const last = commit('Reply on page two');
  await post(root, 1, { title: 'Edited' });
  await comment(root, 1, 22, {}, 'Edited comment');
  await like(root, 1);
  const latest = commit('Edit documents and react');
  await build({ root, revision: latest });
  const json = async name => JSON.parse(await readFile(path.join(root, 'dist', name), 'utf8'));
  assert.equal((await json('index.json')).posts[0].commit_sha, original);
  const detail = await json(`posts/${id(1)}/index.json`);
  assert.equal(detail.commit_sha, original);
  assert.equal(detail.comments[0].commit_sha, first);
  const rest = await json(`posts/${id(1)}/comments/2.json`);
  assert.equal(rest.comments[0].commit_sha, last);
});
