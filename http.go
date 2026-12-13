// Copyright (C) 2026 LIghtJUNction. SPDX-License-Identifier: AGPL-3.0-or-later.
package gitforum

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type Authenticator func(context.Context, *http.Request) (Actor, error)

// NewHandler serves paths relative to its mount point. The host must verify a
// live personal session in authenticate; public static pages receive no token.
func NewHandler(repository *Repository, authenticate Authenticator, writeOrigin string) (http.Handler, error) {
	origin, err := url.Parse(writeOrigin)
	if repository == nil || authenticate == nil || err != nil || origin.Host == "" || origin.User != nil ||
		origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" ||
		(origin.Scheme != "https" && !(origin.Scheme == "http" && net.ParseIP(origin.Hostname()).IsLoopback())) {
		return nil, ErrInvalid
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /context", func(w http.ResponseWriter, r *http.Request) {
		actor, _ := r.Context().Value(actorContextKey{}).(Actor)
		ids := r.URL.Query()["post"]
		if len(ids) > 1 {
			respond(w, nil, ErrInvalid)
			return
		}
		result, err := repository.Context(r.Context(), actor, r.URL.Query().Get("post"))
		respond(w, result, err)
	})
	mux.HandleFunc("POST /posts", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			ID    string `json:"id"`
			Title string `json:"title"`
			Body  string `json:"body"`
		}
		if err := decodeInput(w, r, &input); err != nil {
			respond(w, nil, err)
			return
		}
		actor, _ := r.Context().Value(actorContextKey{}).(Actor)
		result, err := repository.CreatePost(r.Context(), actor, input.ID, input.Title, input.Body)
		respond(w, result, err)
	})
	mux.HandleFunc("PUT /posts/{post}/status", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Version     string `json:"version"`
			Status      string `json:"status"`
			DuplicateOf string `json:"duplicate_of"`
		}
		if err := decodeInput(w, r, &input); err != nil || input.Status == "deleted" {
			respond(w, nil, ErrInvalid)
			return
		}
		actor, _ := r.Context().Value(actorContextKey{}).(Actor)
		result, err := repository.moderate(r.Context(), actor, r.PathValue("post"), input.Version, input.Status, input.DuplicateOf)
		respond(w, result, err)
	})
	mux.HandleFunc("DELETE /posts/{post}", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Version string `json:"version"`
		}
		if err := decodeInput(w, r, &input); err != nil {
			respond(w, nil, err)
			return
		}
		actor, _ := r.Context().Value(actorContextKey{}).(Actor)
		result, err := repository.moderate(r.Context(), actor, r.PathValue("post"), input.Version, "deleted", "")
		respond(w, result, err)
	})
	mux.HandleFunc("POST /posts/{post}/comments", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			ID   string `json:"id"`
			Body string `json:"body"`
		}
		if err := decodeInput(w, r, &input); err != nil {
			respond(w, nil, err)
			return
		}
		actor, _ := r.Context().Value(actorContextKey{}).(Actor)
		result, err := repository.CreateComment(r.Context(), actor, r.PathValue("post"), input.ID, input.Body)
		respond(w, result, err)
	})
	mux.HandleFunc("PUT /posts/{post}/like", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Liked *bool `json:"liked"`
		}
		if err := decodeInput(w, r, &input); err != nil || input.Liked == nil {
			respond(w, nil, ErrInvalid)
			return
		}
		actor, _ := r.Context().Value(actorContextKey{}).(Actor)
		result, err := repository.SetLike(r.Context(), actor, r.PathValue("post"), *input.Liked)
		respond(w, result, err)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		ctx, cancel := context.WithTimeout(r.Context(), 22*time.Second)
		defer cancel()
		actor, err := authenticate(ctx, r)
		if err != nil {
			respond(w, nil, err)
			return
		}
		if _, err := repository.PublicAuthor(actor); err != nil {
			respond(w, nil, err)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			values := r.Header.Values("Origin")
			if len(values) != 1 || values[0] != writeOrigin {
				respond(w, nil, ErrForbidden)
				return
			}
		}
		mux.ServeHTTP(w, r.WithContext(context.WithValue(ctx, actorContextKey{}, actor)))
	}), nil
}

type actorContextKey struct{}

func decodeInput(w http.ResponseWriter, r *http.Request, output any) error {
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" {
		return ErrInvalid
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes*6+8192))
	if err != nil || !utf8.Valid(raw) {
		return ErrInvalid
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if decoder.Decode(output) != nil {
		return ErrInvalid
	}
	if decoder.Decode(new(any)) != io.EOF {
		return ErrInvalid
	}
	return nil
}

func respond(w http.ResponseWriter, data any, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err == nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": data})
		return
	}
	detail := errorDetails(err)
	if detail.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(detail.RetryAfter))
	}
	w.WriteHeader(detail.Status)
	_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": detail.Code,
		"error": map[string]any{"code": detail.Code, "retry_after": detail.RetryAfter}})
}
