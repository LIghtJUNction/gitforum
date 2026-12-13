// Copyright (C) 2026 LIghtJUNction. AGPL-3.0-or-later.
import { execFileSync } from 'node:child_process';
import { existsSync } from 'node:fs';
import { lstat, mkdir, readFile, readdir, rm, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
const AUTHOR_ID = /^[0-9a-f]{64}$/;
const TIMESTAMP = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?Z$/;
const MAX_BODY_BYTES = 64 * 1024;
const PAGE_SIZE = 20;
const decode = new TextDecoder('utf-8', { fatal: true });

function requireValid(condition, message) {
  if (!condition) throw new Error(message);
}

function exactKeys(value, keys, label, optional = []) {
  requireValid(value !== null && typeof value === 'object' && !Array.isArray(value), `${label}: expected object`);
  requireValid(keys.every(key => Object.hasOwn(value, key)) &&
    Object.keys(value).every(key => keys.includes(key) || optional.includes(key)), `${label}: invalid fields`);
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

function timestamp(value, filename) {
  const date = new Date(value);
  requireValid(typeof value === 'string' && TIMESTAMP.test(value) && Number.isFinite(date.getTime()) &&
    date.toISOString().slice(0, 19) === value.slice(0, 19), `${filename}: invalid UTC timestamp`);
}

async function readDocument(filename, kind, id, postID) {
  const bytes = await boundedRead(filename, MAX_BODY_BYTES + 4096);
  const source = decode.decode(bytes);
  const match = /^---\n([^\n]+)\n---\n([\s\S]*)$/.exec(source);
  requireValid(match, `${filename}: expected JSON metadata between --- lines`);
  const metadata = JSON.parse(match[1]);
  const keys = ['schema', 'id', 'author', 'created_at', kind === 'post' ? 'title' : 'post_id'];
  exactKeys(metadata, keys, filename, kind === 'post' ? ['status', 'duplicate_of', 'moderated_at', 'moderated_by'] : []);
  requireValid(metadata.schema === 1 && metadata.id === id && UUID.test(id), `${filename}: invalid schema or ID`);
  exactKeys(metadata.author, ['id', 'name'], `${filename} author`);
  requireValid(typeof metadata.author.id === 'string' && AUTHOR_ID.test(metadata.author.id), `${filename}: invalid author ID`);
  text(metadata.author.name, 80, `${filename} author name`);
  timestamp(metadata.created_at, filename);
  if (kind === 'post') {
    text(metadata.title, 200, `${filename} title`);
    if (metadata.status === undefined) metadata.status = 'open';
    requireValid(['open', 'completed', 'duplicate', 'closed', 'deleted'].includes(metadata.status), `${filename}: invalid status`);
    if (metadata.duplicate_of !== undefined) {
      requireValid(metadata.status === 'duplicate' && typeof metadata.duplicate_of === 'string' &&
        UUID.test(metadata.duplicate_of) && metadata.duplicate_of !== id, `${filename}: invalid duplicate target`);
    }
    if (metadata.moderated_at !== undefined) timestamp(metadata.moderated_at, filename);
    if (metadata.moderated_by !== undefined) {
      requireValid(typeof metadata.moderated_by === 'string' && AUTHOR_ID.test(metadata.moderated_by), `${filename}: invalid moderator ID`);
    }
  } else {
    requireValid(metadata.post_id === postID, `${filename}: comment points to another post`);
  }
  const body = match[2];
  requireValid(body.trim() !== '' && Buffer.byteLength(body, 'utf8') <= MAX_BODY_BYTES && !/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f-\u009f]/u.test(body), `${filename}: invalid Markdown body`);
  return { ...metadata, body };
}

// One history walk for the whole feed. Later edits and separate like files
// never replace a document's creation commit.
function creationCommits(root) {
  const commits = new Map();
  if (!existsSync(path.join(root, '.git'))) return commits;
  const git = (...args) => execFileSync('git', args, { cwd: root, encoding: 'utf8', maxBuffer: 64 * 1024 * 1024 });
  // The boundary commit of a shallow checkout looks like it added every file.
  if (git('rev-parse', '--is-shallow-repository').trim() === 'true') return commits;
  const log = git('log', '--topo-order', '--no-renames', '--diff-filter=A', '--format=%H', '--name-only',
    'HEAD', '--', 'content/posts', 'content/comments');
  let sha;
  for (const line of log.split('\n')) {
    if (/^[0-9a-f]{40}$/.test(line)) sha = line;
    else if (sha && line.endsWith('.md') && !commits.has(line)) commits.set(line, sha);
  }
  return commits;
}

async function loadContent(root) {
  const content = path.join(root, 'content');
  for (const entry of await entries(content)) {
    requireValid(['posts', 'comments', 'likes'].includes(entry.name) && entry.isDirectory(), `content/${entry.name}: unexpected entry`);
  }
  const commits = creationCommits(root);
  const posts = new Map();
  for (const entry of await entries(path.join(content, 'posts'))) {
    const id = entry.name.slice(0, -3);
    requireValid(entry.isFile() && entry.name.endsWith('.md') && UUID.test(id), `content/posts/${entry.name}: invalid post filename`);
    const post = await readDocument(path.join(content, 'posts', entry.name), 'post', id);
    posts.set(id, { ...post, commit_sha: commits.get(`content/posts/${entry.name}`), comments: [], likes: 0 });
  }
  for (const kind of ['comments', 'likes']) {
    const directory = path.join(content, kind);
    for (const group of await entries(directory)) {
      requireValid(group.isDirectory() && UUID.test(group.name) && posts.has(group.name), `content/${kind}/${group.name}: unknown post`);
      const post = posts.get(group.name);
      // A tombstone owns its existing replies and likes but publishes neither.
      if (post.status === 'deleted') continue;
      for (const entry of await entries(path.join(directory, group.name))) {
        const filename = path.join(directory, group.name, entry.name);
        requireValid(entry.isFile(), `${filename}: expected regular file`);
        if (kind === 'comments') {
          const id = entry.name.slice(0, -3);
          requireValid(entry.name.endsWith('.md') && UUID.test(id), `${filename}: invalid comment filename`);
          const comment = await readDocument(filename, 'comment', id, group.name);
          comment.commit_sha = commits.get(`content/comments/${group.name}/${entry.name}`);
          post.comments.push(comment);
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
  const visible = [...posts.values()].filter(post => post.status !== 'deleted');
  for (const post of visible) {
    if (post.duplicate_of) {
      const original = posts.get(post.duplicate_of);
      requireValid(original, `content/posts/${post.id}.md: unknown duplicate target`);
      if (original.status === 'deleted') delete post.duplicate_of;
    }
    post.comments.sort((a, b) => Date.parse(a.created_at) - Date.parse(b.created_at) || a.id.localeCompare(b.id));
  }
  return visible.sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at) || a.id.localeCompare(b.id));
}

function summary(post) {
  return {
    id: post.id, title: post.title, author: post.author.name,
    status: post.status, duplicate_of: post.duplicate_of,
    created_at: post.created_at, commit_sha: post.commit_sha, likes: post.likes, comment_count: post.comments.length,
  };
}

function publicComment(comment) {
  return {
    id: comment.id, body: comment.body, author: comment.author.name,
    created_at: comment.created_at, commit_sha: comment.commit_sha,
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
  await configAt(root);
  const posts = await loadContent(root);
  const sourceRevision = revisionAt(root, revision);
  const output = path.join(root, 'dist');
  const pages = Math.max(1, Math.ceil(posts.length / PAGE_SIZE));
  await rm(output, { recursive: true, force: true });
  for (let number = 1; number <= pages; number += 1) {
    const directory = number === 1 ? output : path.join(output, 'page', String(number));
    await mkdir(directory, { recursive: true });
    const pagePosts = posts.slice((number - 1) * PAGE_SIZE, number * PAGE_SIZE);
    await jsonFile(directory, 'index.json', { schema: 1, page: number, pages, posts: pagePosts.map(summary) });
  }
  for (const post of posts) {
    const directory = path.join(output, 'posts', post.id);
    await mkdir(directory, { recursive: true });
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
  const result = {
    schema: 1,
    revision: sourceRevision,
    mode: sourceRevision ? 'revision' : 'development',
    posts: posts.length,
    comments: posts.reduce((total, post) => total + post.comments.length, 0),
    likes: posts.reduce((total, post) => total + post.likes, 0),
    pages: pages + posts.reduce((total, post) => total + Math.max(1, Math.ceil(post.comments.length / PAGE_SIZE)), 0),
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
