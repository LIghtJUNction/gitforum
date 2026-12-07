/* Copyright (C) 2026 LIghtJUNction. SPDX-License-Identifier: AGPL-3.0-or-later */
(() => {
  const capability = new URL(location.href).searchParams.get('embed');
  if (window.parent === window || !/^[0-9a-f-]{36}$/.test(capability ?? '')) return;

  const writer = document.querySelector('a[data-forum-action]');
  const home = document.querySelector('.site-name');
  if (!writer || !home) return;
  const parentOrigin = new URL(writer.href).origin;
  const base = new URL(home.href);

  for (const link of document.querySelectorAll('a[href]')) {
    if (link.dataset.forumAction) continue;
    const url = new URL(link.href);
    if (url.origin !== base.origin || !url.pathname.startsWith(base.pathname)) {
      if (['http:', 'https:'].includes(url.protocol)) {
        link.target = '_blank';
        link.rel = 'noopener noreferrer';
      }
      continue;
    }
    if (link.getAttribute('href')?.startsWith('#')) continue;
    url.searchParams.set('embed', capability);
    link.href = url.href;
  }

  document.addEventListener('click', event => {
    const link = event.target.closest?.('a[data-forum-action]');
    if (!link || !event.isTrusted || event.defaultPrevented) return;
    event.preventDefault();
    const url = new URL(link.href);
    if (url.origin !== parentOrigin || link.getAttribute('aria-disabled') === 'true') return;
    window.parent.postMessage({
      type: 'gitforum:action',
      capability,
      action: link.dataset.forumAction,
      post: url.searchParams.get('post') ?? undefined,
    }, parentOrigin);
  });

  const like = document.querySelector('a[data-forum-action="like"]');
  if (!like) return;
  const post = new URL(like.href).searchParams.get('post');
  window.addEventListener('message', event => {
    const message = event.data;
    if (event.source !== window.parent || event.origin !== parentOrigin ||
        message?.type !== 'gitforum:like' || message.capability !== capability ||
        message.post !== post) return;
    if (message.status === 'pending') {
      like.setAttribute('aria-disabled', 'true');
      like.textContent = '处理中…';
    } else {
      like.removeAttribute('aria-disabled');
      like.textContent = message.status === 'done'
        ? (message.liked ? '已点赞 · 取消' : '点赞')
        : '重试';
    }
  });
})();
