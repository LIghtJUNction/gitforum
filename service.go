// Copyright (C) 2026 LIghtJUNction. SPDX-License-Identifier: AGPL-3.0-or-later.
package gitforum

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

type Post struct {
	Status      string `json:"status"`
	DuplicateOf string `json:"duplicate_of,omitempty"`
	Version     string `json:"version"`
	ID          string `json:"id"`
	Title       string `json:"title"`
}
type Context struct {
	CanModerate   bool   `json:"can_moderate"`
	SiteURL       string `json:"site_url"`
	RepositoryURL string `json:"repository_url"`
	Author        Actor  `json:"author"`
	Post          *Post  `json:"post,omitempty"`
	Liked         bool   `json:"liked"`
}

type postSnapshot struct {
	record
	blob blob
}

func (r *Repository) readPost(ctx context.Context, id string) (postSnapshot, error) {
	if !uuidPattern.MatchString(id) {
		return postSnapshot{}, ErrInvalid
	}
	value, exists, err := r.read(ctx, "content/posts/"+id+".md")
	if err != nil {
		return postSnapshot{}, err
	}
	if !exists {
		return postSnapshot{}, ErrNotFound
	}
	post, err := decodeRecord(value.Content)
	if err != nil || post.ID != id || post.PostID != "" || !validText(post.Title, 200, false) {
		return postSnapshot{}, ErrUnavailable
	}
	if post.Status == "" {
		post.Status = "open"
	}
	return postSnapshot{record: post, blob: value}, nil
}

func (r *Repository) post(ctx context.Context, id string) (postSnapshot, error) {
	post, err := r.readPost(ctx, id)
	if err == nil && post.Status == "deleted" {
		return postSnapshot{}, ErrNotFound
	}
	return post, err
}

func decodeLike(value blob, postID, authorID string) (like, error) {
	var result like
	if json.Unmarshal(value.Content, &result) != nil || result.Schema != 1 ||
		result.PostID != postID || result.AuthorID != authorID {
		return like{}, ErrUnavailable
	}
	return result, nil
}

func (r *Repository) Context(ctx context.Context, actor Actor, postID string) (Context, error) {
	author, err := r.PublicAuthor(actor)
	if err != nil {
		return Context{}, err
	}
	result := Context{CanModerate: actor.CanModerate, SiteURL: r.SiteURL(), RepositoryURL: r.RepositoryURL(), Author: author}
	if postID == "" {
		return result, nil
	}
	post, err := r.post(ctx, postID)
	if err != nil {
		return Context{}, err
	}
	result.Post = &Post{ID: post.ID, Title: post.Title, Status: post.Status, Version: post.blob.SHA}
	if post.DuplicateOf != "" {
		if _, err := r.post(ctx, post.DuplicateOf); err == nil {
			result.Post.DuplicateOf = post.DuplicateOf
		} else if !errors.Is(err, ErrNotFound) {
			return Context{}, err
		}
	}
	value, exists, err := r.read(ctx, "content/likes/"+postID+"/"+author.ID+".json")
	if err != nil {
		return Context{}, err
	}
	if exists {
		entry, err := decodeLike(value, postID, author.ID)
		if err != nil {
			return Context{}, err
		}
		result.Liked = entry.Liked
	}
	return result, nil
}

func sameSubmission(existing blob, desired record) bool {
	value, err := decodeRecord(existing.Content)
	return err == nil && value.Status != "deleted" && value.ID == desired.ID && value.PostID == desired.PostID &&
		value.Author.ID == desired.Author.ID && value.Title == desired.Title && value.Body == desired.Body
}

func (r *Repository) create(ctx context.Context, path string, value record) (Receipt, error) {
	existing, exists, err := r.read(ctx, path)
	if err != nil {
		return Receipt{}, err
	}
	if exists {
		if sameSubmission(existing, value) {
			return r.replay(path, existing), nil
		}
		return Receipt{}, ErrConflict
	}
	receipt, err := r.put(ctx, path, "", value.Author.ID, encodeRecord(value))
	// Another writer may have committed the same operation ID. Reconcile by
	// reading its content; never replace the original input or retry a PUT.
	if errors.Is(err, ErrConflict) || errors.Is(err, ErrRejected) {
		existing, exists, readErr := r.read(ctx, path)
		if readErr == nil && exists && sameSubmission(existing, value) {
			return r.replay(path, existing), nil
		}
	}
	return receipt, err
}

func validBody(body string) bool {
	return len(body) <= MaxBodyBytes && validText(body, MaxBodyBytes, true)
}

func (r *Repository) CreatePost(ctx context.Context, actor Actor, id, title, body string) (Receipt, error) {
	if !uuidPattern.MatchString(id) || !validText(title, 200, false) || !validBody(body) {
		return Receipt{}, ErrInvalid
	}
	author, err := r.PublicAuthor(actor)
	if err != nil {
		return Receipt{}, err
	}
	release, err := r.acquire(ctx)
	if err != nil {
		return Receipt{}, err
	}
	defer release()
	value := record{Metadata: Metadata{Schema: 1, ID: id, Author: author, Title: title,
		CreatedAt: r.now().UTC().Format(time.RFC3339Nano)}, Body: body}
	return r.create(ctx, "content/posts/"+id+".md", value)
}

func (r *Repository) CreateComment(ctx context.Context, actor Actor, postID, id, body string) (Receipt, error) {
	if !uuidPattern.MatchString(postID) || !uuidPattern.MatchString(id) || !validBody(body) {
		return Receipt{}, ErrInvalid
	}
	author, err := r.PublicAuthor(actor)
	if err != nil {
		return Receipt{}, err
	}
	release, err := r.acquire(ctx)
	if err != nil {
		return Receipt{}, err
	}
	defer release()
	if _, err := r.post(ctx, postID); err != nil {
		return Receipt{}, err
	}
	value := record{Metadata: Metadata{Schema: 1, ID: id, Author: author, PostID: postID,
		CreatedAt: r.now().UTC().Format(time.RFC3339Nano)}, Body: body}
	return r.create(ctx, "content/comments/"+postID+"/"+id+".md", value)
}

// SetLike records the requested state. It is deliberately not a toggle, so a
// retried request cannot reverse a successful vote after a lost response.
func (r *Repository) SetLike(ctx context.Context, actor Actor, postID string, liked bool) (Receipt, error) {
	if !uuidPattern.MatchString(postID) {
		return Receipt{}, ErrInvalid
	}
	author, err := r.PublicAuthor(actor)
	if err != nil {
		return Receipt{}, err
	}
	release, err := r.acquire(ctx)
	if err != nil {
		return Receipt{}, err
	}
	defer release()
	if _, err := r.post(ctx, postID); err != nil {
		return Receipt{}, err
	}
	path := "content/likes/" + postID + "/" + author.ID + ".json"
	existing, exists, err := r.read(ctx, path)
	if err != nil {
		return Receipt{}, err
	}
	if exists {
		entry, err := decodeLike(existing, postID, author.ID)
		if err != nil {
			return Receipt{}, err
		}
		if entry.Liked == liked {
			return r.replay(path, existing), nil
		}
	}
	content, _ := json.Marshal(like{Schema: 1, PostID: postID, AuthorID: author.ID, Liked: liked})
	return r.put(ctx, path, existing.SHA, author.ID, append(content, '\n'))
}
