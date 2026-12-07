// Copyright (C) 2026 LIghtJUNction. AGPL-3.0-or-later.
import assert from 'node:assert/strict';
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

test('renders posts, comments and likes with the configured project prefix', async t => {
  const root = await fixture(t);
  const source = await post(root, 1);
  const original = await readFile(source);
  await comment(root, 1, 2);
  await like(root, 1);
  await like(root, 1, 'c'.repeat(64), false);
  const result = await build({ root, revision });
  assert.deepEqual(result, { schema: 1, revision, mode: 'revision', posts: 1, comments: 1, likes: 1, pages: 3 });
  assert.deepEqual(await readFile(source), original);
  const index = await readFile(path.join(root, 'dist/index.html'), 'utf8');
  assert.match(index, new RegExp(`href="https://community.example/project/posts/${id(1)}/"`));
  assert.match(index, /target="_top" data-forum-action="post" href="https:\/\/accounts.example\/forum\/write"/);
  assert.match(index, /1 条评论/);
  assert.match(index, /1 人赞过/);
  assert.match(index, /href="https:\/\/community.example\/project\/assets\/style.css"/);
  const thread = await readFile(path.join(root, `dist/posts/${id(1)}/index.html`), 'utf8');
  assert.match(thread, /<strong>Markdown<\/strong>/);
  assert.match(thread, /这是一条评论/);
  assert.match(thread, new RegExp(`post=${id(1)}&amp;action=comment`));
  assert.match(thread, new RegExp(`post=${id(1)}&amp;action=like`));
  assert.equal((thread.match(/target="_top"/g) ?? []).length, 3);
  assert.equal((thread.match(/<script\b/g) ?? []).length, 1);
  assert.match(thread, /<script defer src="https:\/\/community.example\/project\/assets\/embed.js"><\/script>/);
  assert.doesNotMatch(thread, /<iframe\b|<img\b/);
  assert.deepEqual(JSON.parse(await readFile(path.join(root, 'dist/build.json'))), result);
});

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
  const detail = await json(`posts/${id(1)}/index.json`);
  assert.equal(detail.body, '正文中的 **Markdown**。\n');
  assert.equal(detail.comments.length, 20);
  assert.equal(detail.comment_pages, 2);
  const rest = await json(`posts/${id(1)}/comments/2.json`);
  assert.deepEqual(rest.comments.map(comment => comment.id), [id(22)]);
  assert.equal(JSON.stringify(detail).includes(author.id), false);
});

test('escapes metadata and Markdown HTML and refuses dangerous links and images', async t => {
  const root = await fixture(t);
  const title = '<img src=x onerror="alert(1)">';
  await post(root, 1, { title, author: { ...author, name: '<script>alert(1)</script>' } }, [
    '<script>alert(1)</script>',
    '',
    '[危险](javascript:alert(1))',
    '[实体](jav&#x61;script:alert(1))',
    '![内联](data:image/svg+xml;base64,PHN2Zz4=)',
    '![图片](https://images.example/image.png)',
    '[链接](https://docs.example/guide)',
    '',
    '```html',
    '<img src=x onerror=alert(1)>',
    '```',
  ].join('\n'));
  await build({ root, revision });
  const html = await readFile(path.join(root, `dist/posts/${id(1)}/index.html`), 'utf8');
  assert.equal((html.match(/<script\b/g) ?? []).length, 1);
  assert.doesNotMatch(html, /<img\b|href="javascript:|src="data:|href="data:/i);
  assert.match(html, /&lt;script&gt;alert\(1\)&lt;\/script&gt;/);
  assert.match(html, /&lt;img src=x onerror=&quot;alert\(1\)&quot;&gt;/);
  assert.match(html, /href="https:\/\/images.example\/image.png" rel="nofollow ugc noopener noreferrer"/);
  assert.match(html, /href="https:\/\/docs.example\/guide" rel="nofollow ugc noopener noreferrer"/);
  assert.match(html, /default-src 'none'; style-src https:\/\/community\.example; script-src https:\/\/community\.example/);
});

test('paginates 41 posts without repeating or skipping a post', async t => {
  const root = await fixture(t);
  for (let number = 1; number <= 41; number += 1) {
    await post(root, number, { created_at: `2026-12-08T00:00:${String(number).padStart(2, '0')}Z` });
  }
  await build({ root, revision });
  const pages = await Promise.all(['index.html', 'page/2/index.html', 'page/3/index.html'].map(name => readFile(path.join(root, 'dist', name), 'utf8')));
  assert.deepEqual(pages.map(html => (html.match(/class="post-row"/g) ?? []).length), [20, 20, 1]);
  const found = pages.flatMap(html => [...html.matchAll(/href="https:\/\/community.example\/project\/posts\/([a-f0-9-]+)\/"/g)].map(match => match[1]));
  assert.equal(new Set(found).size, 41);
  assert.equal(found[0], id(41));
  assert.equal(found.at(-1), id(1));
  assert.match(pages[0], /href="https:\/\/community.example\/project\/page\/2\/" rel="next"/);
  assert.match(pages[1], /href="https:\/\/community.example\/project\/" rel="prev"/);
  assert.doesNotMatch(pages[2], /rel="next"/);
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
  assert.match(await readFile(path.join(root, 'dist/index.html'), 'utf8'), /还没有讨论/);
  assert.match(await readFile(path.join(root, 'dist/404.html'), 'utf8'), /没有找到这个页面/);
});

test('rejects invalid metadata, IDs and UTC dates before replacing existing output', async t => {
  const cases = [
    { schema: 2 },
    { id: id(2) },
    { extra: true },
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
