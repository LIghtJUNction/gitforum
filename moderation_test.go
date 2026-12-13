// Copyright (C) 2026 LIghtJUNction. SPDX-License-Identifier: AGPL-3.0-or-later.
package gitforum

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestModerationHTTP(t *testing.T) {
	r, f, advance := fixture(t)
	first := createTestPost(t, r)
	const path = "/posts/" + testPostID
	const endpoint = path + "/status"
	body := func(version, status string) string {
		return fmt.Sprintf(`{"status":%q,"version":%q}`, status, version)
	}
	admin := Actor{ID: "admin-17", CanModerate: true}
	h, err := NewHandler(r, func(context.Context, *http.Request) (Actor, error) { return admin, nil }, testOrigin)
	if err != nil {
		t.Fatal(err)
	}
	done := body(first.BlobSHA, "completed")
	remove := fmt.Sprintf(`{"version":%q}`, first.BlobSHA)
	member := handler(t, r, true)
	for _, tc := range []struct {
		handler                      http.Handler
		method, url, payload, origin string
		code                         int
	}{
		{member, "PUT", endpoint, done, testOrigin, 403},
		{member, "DELETE", path, remove, testOrigin, 403},
		{h, "PUT", endpoint, done, "", 403},
		{h, "DELETE", path, remove, "https://wrong.example", 403},
		{h, "PUT", endpoint, body(first.BlobSHA, "deleted"), testOrigin, 400},
		{h, "PUT", endpoint, body(first.BlobSHA, "other"), testOrigin, 400},
		{h, "DELETE", path, "{}", testOrigin, 400},
	} {
		if got := requestJSON(tc.handler, tc.method, tc.url, tc.payload, tc.origin); got.Code != tc.code {
			t.Fatalf("%s %s: %d %s", tc.method, tc.url, got.Code, got.Body)
		}
	}
	if len(f.puts()) != 1 {
		t.Fatal("unexpected mutation")
	}
	advance()
	change := func(method, url, payload string) Receipt {
		t.Helper()
		w := requestJSON(h, method, url, payload, testOrigin)
		var response struct{ Data Receipt }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Data.BlobSHA == "" {
			t.Fatalf("%s %s: %d %s", method, url, w.Code, w.Body)
		}
		return response.Data
	}
	closed := change("PUT", endpoint, done)
	if repeated := change("PUT", endpoint, done); !repeated.Replayed || repeated.BlobSHA != closed.BlobSHA || len(f.puts()) != 2 {
		t.Fatalf("repeated close: %+v", repeated)
	}
	ctx := context.Background()
	state, err := r.Context(ctx, admin, testPostID)
	if err != nil || !state.CanModerate || state.Post.Status != "completed" || state.Post.Version != closed.BlobSHA {
		t.Fatalf("closed context: %+v %v", state, err)
	}
	entry, err := decodeRecord(f.content(closed.Path).data)
	public, _ := r.PublicAuthor(admin)
	if err != nil || entry.Author.Name != "Alice" || entry.ModeratedBy != public.ID || entry.ModeratedAt == "" || entry.Body != "# Hello\n\n正文 **Markdown**" {
		t.Fatalf("content or attribution changed: %+v %v", entry, err)
	}
	if w := requestJSON(h, "DELETE", path, remove, testOrigin); w.Code != 409 {
		t.Fatalf("stale delete: %d", w.Code)
	}
	advance()
	if _, err := r.CreateComment(ctx, alice(), testPostID, testCommentID, "Still discussing"); err != nil {
		t.Fatal(err)
	}
	advance()
	reopened := change("PUT", endpoint, body(closed.BlobSHA, "open"))
	advance()
	remove = fmt.Sprintf(`{"version":%q}`, reopened.BlobSHA)
	deleted := change("DELETE", path, remove)
	if !change("DELETE", path, remove).Replayed {
		t.Fatal("delete replay")
	}
	if raw := string(f.content(deleted.Path).data); strings.Contains(raw, "A real post") || strings.Contains(raw, "Hello") {
		t.Fatal("unredacted tombstone")
	}
	_, err = r.Context(ctx, admin, testPostID)
	assertCode(t, err, "POST_NOT_FOUND")
	_, err = r.CreateComment(ctx, alice(), testPostID, testCommentID, "Still discussing")
	assertCode(t, err, "POST_NOT_FOUND")
	_, err = r.SetLike(ctx, alice(), testPostID, true)
	assertCode(t, err, "POST_NOT_FOUND")
	_, err = r.moderate(ctx, admin, testPostID, deleted.BlobSHA, "open", "")
	assertCode(t, err, "POST_NOT_FOUND")
	_, err = r.CreatePost(ctx, alice(), testPostID, "A real post", "# Hello\n\n正文 **Markdown**")
	assertCode(t, err, "CONTENT_CONFLICT")
}

func TestDuplicateAndOrdinaryClose(t *testing.T) {
	r, _, advance := fixture(t)
	ctx := context.Background()
	admin := Actor{ID: "admin-17", CanModerate: true}
	first := createTestPost(t, r)
	change := func(version, status, target string) (Receipt, error) {
		return r.moderate(ctx, admin, testPostID, version, status, target)
	}
	advance()
	_, err := change(first.BlobSHA, "duplicate", testPostID)
	assertCode(t, err, "INVALID_INPUT")
	_, err = change(first.BlobSHA, "closed", testCommentID)
	assertCode(t, err, "INVALID_INPUT")
	_, err = change(first.BlobSHA, "duplicate", testCommentID)
	assertCode(t, err, "POST_NOT_FOUND")
	original, err := r.CreatePost(ctx, alice(), testCommentID, "Original", "Text")
	if err != nil {
		t.Fatal(err)
	}
	advance()
	dup, err := change(first.BlobSHA, "duplicate", testCommentID)
	if err != nil {
		t.Fatal(err)
	}
	state, err := r.Context(ctx, alice(), testPostID)
	if err != nil || state.CanModerate || state.Post.Status != "duplicate" || state.Post.DuplicateOf != testCommentID {
		t.Fatal("missing duplicate reference")
	}
	advance()
	_, err = r.moderate(ctx, admin, testCommentID, original.BlobSHA, "duplicate", testPostID)
	assertCode(t, err, "INVALID_INPUT")
	_, err = r.moderate(ctx, admin, testCommentID, original.BlobSHA, "deleted", "")
	if err != nil {
		t.Fatal(err)
	}
	state, err = r.Context(ctx, alice(), testPostID)
	if err != nil || state.Post.DuplicateOf != "" {
		t.Fatal("dangling reference")
	}
	advance()
	reopened, err := change(dup.BlobSHA, "open", "")
	if err != nil {
		t.Fatal(err)
	}
	advance()
	closed, err := change(reopened.BlobSHA, "closed", "")
	if err != nil {
		t.Fatal(err)
	}
	advance()
	if _, err = change(closed.BlobSHA, "duplicate", ""); err != nil {
		t.Fatal(err)
	}
}
