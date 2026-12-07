// Copyright (C) 2026 LIghtJUNction. AGPL-3.0-or-later.
import { execFileSync } from 'node:child_process';
import { copyFile, lstat, mkdir, readFile, readdir, rm, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import MarkdownIt from 'markdown-it';

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
const AUTHOR_ID = /^[0-9a-f]{64}$/;
const TIMESTAMP = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?Z$/;
const MAX_BODY_BYTES = 64 * 1024;
const PAGE_SIZE = 20;
const decode = new TextDecoder('utf-8', { fatal: true });

function requireValid(condition, message) {
  if (!condition) throw new Error(message);
}

function exactKeys(value, keys, label) {
  requireValid(value !== null && typeof value === 'object' && !Array.isArray(value), `${label}: expected object`);
  requireValid(Object.keys(value).length === keys.length && keys.every(key => Object.hasOwn(value, key)), `${label}: invalid fields`);
}

function text(value, maximum, label, allowEmpty = false) {
  requireValid(typeof value === 'string' && [...value].length <= maximum, `${label}: invalid length`);
  requireValid((allowEmpty || value.trim() !== '') && !/[\u0000-\u001f\u007f-\u009f]/u.test(value), `${label}: invalid text`);
}

function httpsURL(value, label) {
  requireValid(typeof value === 'string', `${label}: expected HTTPS URL`);
  const url = new URL(value);
  requireValid(url.protocol === 'https:' && !url.username && !url.password && !url.search && !url.hash, `${label}: expected HTTPS URL without credentials, query or fragment`);
  return url;
}

async function configAt(root) {
  const value = JSON.parse(decode.decode(await boundedRead(path.join(root, 'forum.config.json'), 4096)));
  exactKeys(value, ['title', 'description', 'base_url', 'write_url'], 'forum.config.json');
  text(value.title, 80, 'forum title');
  text(value.description, 240, 'forum description', true);
  const base = httpsURL(value.base_url, 'base_url');
  if (!base.pathname.endsWith('/')) base.pathname += '/';
  value.base_url = base.href;
  value.write_url = httpsURL(value.write_url, 'write_url').href;
  return value;
}

async function boundedRead(filename, maximum) {
  const info = await lstat(filename);
  requireValid(info.isFile() && !info.isSymbolicLink() && info.size <= maximum, `${filename}: invalid file or size`);
  const bytes = await readFile(filename);
  requireValid(bytes.length <= maximum, `${filename}: file too large`);
  return bytes;
}

async function entries(directory) {
  try {
    const info = await lstat(directory);
    requireValid(info.isDirectory() && !info.isSymbolicLink(), `${directory}: expected directory`);
    return (await readdir(directory, { withFileTypes: true }))
      .filter(entry => entry.name !== '.gitkeep')
      .sort((a, b) => a.name.localeCompare(b.name, 'en'));
  } catch (error) {
    if (error.code === 'ENOENT') return [];
    throw error;
  }
}

async function readDocument(filename, kind, id, postID) {
  const bytes = await boundedRead(filename, MAX_BODY_BYTES + 4096);
  const source = decode.decode(bytes);
  const match = /^---\n([^\n]+)\n---\n([\s\S]*)$/.exec(source);
  requireValid(match, `${filename}: expected JSON metadata between --- lines`);
  const metadata = JSON.parse(match[1]);
  const keys = ['schema', 'id', 'author', 'created_at', kind === 'post' ? 'title' : 'post_id'];
  exactKeys(metadata, keys, filename);
  requireValid(metadata.schema === 1 && metadata.id === id && UUID.test(id), `${filename}: invalid schema or ID`);
  exactKeys(metadata.author, ['id', 'name'], `${filename} author`);
  requireValid(typeof metadata.author.id === 'string' && AUTHOR_ID.test(metadata.author.id), `${filename}: invalid author ID`);
  text(metadata.author.name, 80, `${filename} author name`);
  const date = new Date(metadata.created_at);
  requireValid(typeof metadata.created_at === 'string' && TIMESTAMP.test(metadata.created_at) && Number.isFinite(date.getTime()) && date.toISOString().slice(0, 19) === metadata.created_at.slice(0, 19), `${filename}: invalid UTC timestamp`);
  if (kind === 'post') text(metadata.title, 200, `${filename} title`);
  else requireValid(metadata.post_id === postID, `${filename}: comment points to another post`);
  const body = match[2];
  requireValid(body.trim() !== '' && Buffer.byteLength(body, 'utf8') <= MAX_BODY_BYTES && !/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f-\u009f]/u.test(body), `${filename}: invalid Markdown body`);
  return { ...metadata, body };
}

async function loadContent(root) {
  const content = path.join(root, 'content');
  for (const entry of await entries(content)) {
    requireValid(['posts', 'comments', 'likes'].includes(entry.name) && entry.isDirectory(), `content/${entry.name}: unexpected entry`);
  }
  const posts = new Map();
  for (const entry of await entries(path.join(content, 'posts'))) {
    const id = entry.name.slice(0, -3);
    requireValid(entry.isFile() && entry.name.endsWith('.md') && UUID.test(id), `content/posts/${entry.name}: invalid post filename`);
    const post = await readDocument(path.join(content, 'posts', entry.name), 'post', id);
    posts.set(id, { ...post, comments: [], likes: 0 });
  }
  for (const kind of ['comments', 'likes']) {
    const directory = path.join(content, kind);
    for (const group of await entries(directory)) {
      requireValid(group.isDirectory() && UUID.test(group.name) && posts.has(group.name), `content/${kind}/${group.name}: unknown post`);
      const post = posts.get(group.name);
      for (const entry of await entries(path.join(directory, group.name))) {
        const filename = path.join(directory, group.name, entry.name);
        requireValid(entry.isFile(), `${filename}: expected regular file`);
        if (kind === 'comments') {
          const id = entry.name.slice(0, -3);
          requireValid(entry.name.endsWith('.md') && UUID.test(id), `${filename}: invalid comment filename`);
          post.comments.push(await readDocument(filename, 'comment', id, group.name));
        } else {
          const authorID = entry.name.slice(0, -5);
          requireValid(entry.name.endsWith('.json') && AUTHOR_ID.test(authorID), `${filename}: invalid like filename`);
          const bytes = await boundedRead(filename, 1024);
          const like = JSON.parse(decode.decode(bytes));
          exactKeys(like, ['schema', 'post_id', 'author_id', 'liked'], filename);
          requireValid(like.schema === 1 && like.post_id === group.name && like.author_id === authorID && typeof like.liked === 'boolean', `${filename}: invalid like record`);
          if (like.liked) post.likes += 1;
        }
      }
    }
  }
  for (const post of posts.values()) {
    post.comments.sort((a, b) => Date.parse(a.created_at) - Date.parse(b.created_at) || a.id.localeCompare(b.id));
  }
  return [...posts.values()].sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at) || a.id.localeCompare(b.id));
}

function escape(value) {
  return String(value).replace(/[&<>"']/g, char => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[char]);
}

function renderer(config) {
  const markdown = new MarkdownIt({ html: false, linkify: false, typographer: false });
  markdown.validateLink = value => {
    try {
      const url = new URL(value, config.base_url);
      return ['https:', 'http:', 'mailto:'].includes(url.protocol) && !url.username && !url.password;
    } catch {
      return false;
    }
  };
  markdown.renderer.rules.link_open = (tokens, index, options, env, self) => {
    tokens[index].attrSet('rel', 'nofollow ugc noopener noreferrer');
    return self.renderToken(tokens, index, options);
  };
  // Images stay explicit links, so reading a discussion never contacts an image host.
  markdown.renderer.rules.image = (tokens, index) => {
    const token = tokens[index];
    return `<a href="${escape(token.attrGet('src'))}" rel="nofollow ugc noopener noreferrer">${escape(token.content || '查看图片')}</a>`;
  };
  return markdown;
}

function siteURL(config, route = '') {
  return new URL(route, config.base_url).href;
}

function writerURL(config, postID, action) {
  const url = new URL(config.write_url);
  if (postID) {
    url.searchParams.set('post', postID);
    url.searchParams.set('action', action);
  }
  return url.href;
}

function timeHTML(value) {
  return `<time datetime="${escape(value)}" title="${escape(value)}">${escape(value.slice(0, 10))}</time>`;
}

function page(config, title, content, route, description = config.description) {
  return `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <meta name="color-scheme" content="light dark">
  <meta name="referrer" content="no-referrer">
  <meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src ${escape(new URL(config.base_url).origin)}; script-src ${escape(new URL(config.base_url).origin)}; base-uri 'none'; form-action 'none'">
  <meta name="description" content="${escape(description)}">
  <title>${escape(title === config.title ? title : `${title} · ${config.title}`)}</title>
  <link rel="canonical" href="${escape(siteURL(config, route))}">
  <link rel="stylesheet" href="${escape(siteURL(config, 'assets/style.css'))}">
  <script defer src="${escape(siteURL(config, 'assets/embed.js'))}"></script>
</head>
<body>
  <a class="skip-link" href="#main">跳到正文</a>
  <header class="site-header">
    <a class="site-name" href="${escape(config.base_url)}">${escape(config.title)}</a>
    <nav aria-label="主导航"><a class="button" target="_top" data-forum-action="post" href="${escape(writerURL(config))}">发帖</a></nav>
  </header>
  <main id="main">${content}</main>
  <footer class="site-footer"><a href="${escape(config.base_url)}">${escape(config.title)}</a><span>公开讨论</span></footer>
</body>
</html>
`;
}

function indexHTML(config, posts, pageNumber, totalPages) {
  const heading = `<div class="page-heading"><h1>讨论</h1>${config.description ? `<p>${escape(config.description)}</p>` : ''}</div>`;
  const rows = posts.map(post => `<li class="post-row">
  <h2><a href="${escape(siteURL(config, `posts/${post.id}/`))}">${escape(post.title)}</a></h2>
  <div class="post-meta"><span>${escape(post.author.name)}</span>${timeHTML(post.created_at)}<span>${post.comments.length} 条评论</span><span>${post.likes} 人赞过</span></div>
</li>`).join('\n');
  const list = posts.length ? `<ul class="post-list">${rows}</ul>` : `<section class="empty-state"><h2>还没有讨论</h2><p>发出第一篇帖子，开始交流。</p><a target="_top" data-forum-action="post" href="${escape(writerURL(config))}">发帖</a></section>`;
  const pageLink = number => siteURL(config, number === 1 ? '' : `page/${number}/`);
  const navigation = totalPages > 1 ? `<nav class="pagination" aria-label="讨论分页">${pageNumber > 1 ? `<a href="${escape(pageLink(pageNumber - 1))}" rel="prev">上一页</a>` : '<span></span>'}<span>第 ${pageNumber} / ${totalPages} 页</span>${pageNumber < totalPages ? `<a href="${escape(pageLink(pageNumber + 1))}" rel="next">下一页</a>` : '<span></span>'}</nav>` : '';
  return page(config, pageNumber === 1 ? config.title : `讨论 · 第 ${pageNumber} 页`, heading + list + navigation, pageNumber === 1 ? '' : `page/${pageNumber}/`);
}

function postHTML(config, post, markdown) {
  const comments = post.comments.map(comment => `<article class="comment" id="comment-${comment.id}">
  <header class="comment-meta"><span class="author">${escape(comment.author.name)}</span><a href="#comment-${comment.id}" aria-label="此评论的永久链接">${timeHTML(comment.created_at)}</a></header>
  <div class="prose">${markdown.render(comment.body)}</div>
</article>`).join('\n');
  const content = `<a class="back-link" href="${escape(config.base_url)}">返回讨论</a>
<article class="discussion">
  <header class="discussion-header"><h1>${escape(post.title)}</h1><div class="post-meta"><span>${escape(post.author.name)}</span>${timeHTML(post.created_at)}</div></header>
  <div class="prose">${markdown.render(post.body)}</div>
  <footer class="discussion-actions"><a class="button secondary" target="_top" data-forum-action="like" href="${escape(writerURL(config, post.id, 'like'))}">赞 · ${post.likes}</a><a target="_top" data-forum-action="comment" href="${escape(writerURL(config, post.id, 'comment'))}">发表评论</a></footer>
</article>
<section class="comments" aria-labelledby="comments-heading"><div class="section-heading"><h2 id="comments-heading">评论 <span>${post.comments.length}</span></h2></div>${comments || '<p class="empty-comments">还没有评论。</p>'}</section>`;
  return page(config, post.title, content, `posts/${post.id}/`, post.title);
}

function summary(post) {
  return {
    id: post.id, title: post.title, author: post.author.name,
    created_at: post.created_at, likes: post.likes, comment_count: post.comments.length,
  };
}

function publicComment(comment) {
  return {
    id: comment.id, body: comment.body, author: comment.author.name,
    created_at: comment.created_at,
  };
}

async function jsonFile(directory, filename, data) {
  await writeFile(path.join(directory, filename), JSON.stringify(data) + '\n');
}

function revisionAt(root, requested) {
  if (requested !== undefined && requested !== '') {
    requireValid(typeof requested === 'string' && /^[0-9a-f]{40}$/.test(requested), 'GITHUB_SHA must be a full lowercase Git commit SHA');
    return requested;
  }
  try {
    const revision = execFileSync('git', ['rev-parse', 'HEAD'], { cwd: root, encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] }).trim();
    if (/^[0-9a-f]{40}$/.test(revision)) return revision;
  } catch {
    // A source export without Git metadata is a development build.
  }
  return null;
}

export async function build({ root = process.cwd(), revision = process.env.GITHUB_SHA } = {}) {
  root = path.resolve(root);
  const config = await configAt(root);
  const posts = await loadContent(root);
  const sourceRevision = revisionAt(root, revision);
  const markdown = renderer(config);
  const output = path.join(root, 'dist');
  const pages = Math.max(1, Math.ceil(posts.length / PAGE_SIZE));
  await rm(output, { recursive: true, force: true });
  await mkdir(path.join(output, 'assets'), { recursive: true });
  for (const name of ['style.css', 'embed.js']) {
    await copyFile(new URL(`../assets/${name}`, import.meta.url), path.join(output, 'assets', name));
  }
  for (let number = 1; number <= pages; number += 1) {
    const directory = number === 1 ? output : path.join(output, 'page', String(number));
    await mkdir(directory, { recursive: true });
    const pagePosts = posts.slice((number - 1) * PAGE_SIZE, number * PAGE_SIZE);
    await writeFile(path.join(directory, 'index.html'), indexHTML(config, pagePosts, number, pages));
    await jsonFile(directory, 'index.json', { schema: 1, page: number, pages, posts: pagePosts.map(summary) });
  }
  for (const post of posts) {
    const directory = path.join(output, 'posts', post.id);
    await mkdir(directory, { recursive: true });
    await writeFile(path.join(directory, 'index.html'), postHTML(config, post, markdown));
    const comments = post.comments.map(publicComment);
    const commentPages = Math.max(1, Math.ceil(comments.length / PAGE_SIZE));
    await jsonFile(directory, 'index.json', {
      schema: 1, ...summary(post), body: post.body,
      comment_pages: commentPages, comments: comments.slice(0, PAGE_SIZE),
    });
    if (commentPages > 1) await mkdir(path.join(directory, 'comments'));
    for (let number = 2; number <= commentPages; number += 1) {
      await jsonFile(path.join(directory, 'comments'), `${number}.json`, {
        schema: 1, post: post.id, page: number, pages: commentPages,
        comments: comments.slice((number - 1) * PAGE_SIZE, number * PAGE_SIZE),
      });
    }
  }
  await writeFile(path.join(output, '404.html'), page(config, '没有找到这个页面', `<section class="empty-state"><h1>没有找到这个页面</h1><p>检查链接，或返回讨论列表。</p><a href="${escape(config.base_url)}">返回讨论</a></section>`, '404.html'));
  const result = {
    schema: 1,
    revision: sourceRevision,
    mode: sourceRevision ? 'revision' : 'development',
    posts: posts.length,
    comments: posts.reduce((total, post) => total + post.comments.length, 0),
    likes: posts.reduce((total, post) => total + post.likes, 0),
    pages: pages + posts.length + 1,
  };
  await writeFile(path.join(output, 'build.json'), JSON.stringify(result, null, 2) + '\n');
  return result;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  build().then(result => console.log(JSON.stringify(result))).catch(error => {
    console.error(`GitForum build failed: ${error.message}`);
    process.exitCode = 1;
  });
}
