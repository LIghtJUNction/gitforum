// Copyright (C) 2026 LIghtJUNction. SPDX-License-Identifier: AGPL-3.0-or-later.
package gitforum

import (
	"context"
	"strings"
	"time"
)

func validStatus(id, status, target string) bool {
	switch status {
	case "open", "closed", "completed", "deleted":
		return target == ""
	case "duplicate":
		return target == "" || (target != id && uuidPattern.MatchString(target))
	}
	return false
}

func validModeration(m Metadata) bool {
	if m.Status == "" && m.DuplicateOf == "" && m.ModeratedAt == "" && m.ModeratedBy == "" {
		return true // Unmoderated posts and comments.
	}
	if m.PostID != "" || !validStatus(m.ID, m.Status, m.DuplicateOf) {
		return false
	}
	if m.ModeratedAt != "" {
		if _, err := time.Parse(time.RFC3339Nano, m.ModeratedAt); err != nil || !strings.HasSuffix(m.ModeratedAt, "Z") {
			return false
		}
	}
	return m.ModeratedBy == "" || (len(m.ModeratedBy) == 64 && shaPattern.MatchString(m.ModeratedBy))
}

// Serialize with comments and reactions. A close leaves discussion open. A
// deletion reserves the original ID permanently, including on create retries.
func (r *Repository) moderate(ctx context.Context, actor Actor, id, version, status, target string) (Receipt, error) {
	if !actor.CanModerate {
		return Receipt{}, ErrForbidden
	}
	moderator, err := r.PublicAuthor(actor)
	if err != nil {
		return Receipt{}, err
	}
	if !uuidPattern.MatchString(id) || !shaPattern.MatchString(version) || !validStatus(id, status, target) {
		return Receipt{}, ErrInvalid
	}
	release, err := r.acquire(ctx)
	if err != nil {
		return Receipt{}, err
	}
	defer release()
	post, err := r.readPost(ctx, id)
	if err != nil {
		return Receipt{}, err
	}
	path := "content/posts/" + id + ".md"
	if post.Status == status && post.DuplicateOf == target {
		return r.replay(path, post.blob), nil
	}
	if post.Status == "deleted" {
		return Receipt{}, ErrNotFound
	}
	if post.blob.SHA != version {
		return Receipt{}, ErrConflict
	}
	if target != "" {
		original, err := r.post(ctx, target)
		if err != nil {
			return Receipt{}, err
		}
		if original.Status == "duplicate" {
			return Receipt{}, ErrInvalid
		}
	}
	post.Status, post.DuplicateOf = status, target
	post.ModeratedAt = r.now().UTC().Format(time.RFC3339Nano)
	post.ModeratedBy = moderator.ID
	if status == "deleted" {
		post.Title, post.Body = "[deleted]", "[deleted]"
	}
	return r.put(ctx, path, version, moderator.ID, encodeRecord(post.record))
}
