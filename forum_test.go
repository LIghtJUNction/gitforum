// Copyright (C) 2026 LIghtJUNction. SPDX-License-Identifier: AGPL-3.0-or-later.
package gitforum

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testPostID    = "bca53615-73ad-4a41-9eaf-20e421947822"
	testCommentID = "50e696ae-8c3d-4b63-8fa9-7d39eeed8596"
	testToken     = "test-only-github-token-for-contents"
	testOrigin    = "https://account.example"
	testBranch    = "content/main"
)

type storedFile struct {
	data []byte
	sha  string
}
type observedRequest struct {
	Method, Path, Ref, Branch, SHA, Authorization string
	Content                                       []byte
}

// contentsServer is a stateful GitHub Contents substitute: creating an existing
// file or updating the wrong SHA fails, and reads return the committed bytes.
type contentsServer struct {
	t        *testing.T
	server   *httptest.Server
	mu       sync.Mutex
	files    map[string]storedFile
	requests []observedRequest
	before   func(http.ResponseWriter, *http.Request) bool
	afterPut func(http.ResponseWriter, *http.Request) bool
}

func newContentsServer(t *testing.T) *contentsServer {
	t.Helper()
	f := &contentsServer{t: t, files: make(map[string]storedFile)}
	f.server = httptest.NewServer(http.HandlerFunc(f.serveHTTP))
	t.Cleanup(f.server.Close)
	return f
}

func fileSHA(data []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(data))
	_, _ = h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

func (f *contentsServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	const prefix = "/repos/example/forum/contents/"
	observation := observedRequest{Method: r.Method, Path: strings.TrimPrefix(r.URL.Path, prefix),
		Ref: r.URL.Query().Get("ref"), Authorization: r.Header.Get("Authorization")}
	var payload struct {
		Message, Branch, SHA, Content string
		Author, Committer             struct{ Name, Email string }
	}
	if r.Method == http.MethodPut {
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			f.t.Errorf("invalid Contents request JSON: %v", err)
			w.WriteHeader(400)
			return
		}
		for _, identity := range []struct{ Name, Email string }{payload.Author, payload.Committer} {
			if identity.Name != "GitForum" || identity.Email != "gitforum@users.invalid" {
				f.t.Errorf("unexpected Git commit identity: %#v", identity)
			}
		}
		var err error
		observation.Content, err = base64.StdEncoding.DecodeString(payload.Content)
		if err != nil {
			f.t.Errorf("invalid Contents base64: %v", err)
			w.WriteHeader(422)
			return
		}
		observation.Branch, observation.SHA = payload.Branch, payload.SHA
	}
	f.mu.Lock()
	f.requests = append(f.requests, observation)
	before, afterPut := f.before, f.afterPut
	f.mu.Unlock()
	if !strings.HasPrefix(r.URL.Path, prefix) || observation.Authorization != "Bearer "+testToken {
		f.t.Errorf("wrong GitHub destination or auth: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(401)
		return
	}
	if r.Header.Get("Accept") != "application/vnd.github+json" || r.Header.Get("User-Agent") == "" || r.Header.Get("X-GitHub-Api-Version") == "" {
		f.t.Error("missing GitHub API request headers")
	}
	if before != nil && before(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	f.mu.Lock()
	current, exists := f.files[observation.Path]
	switch r.Method {
	case http.MethodGet:
		f.mu.Unlock()
		if observation.Ref != testBranch {
			f.t.Errorf("GET used ref %q", observation.Ref)
			w.WriteHeader(422)
			return
		}
		if !exists {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		encoded := base64.StdEncoding.EncodeToString(current.data)
		if len(encoded) > 60 {
			encoded = encoded[:60] + "\n" + encoded[60:]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "file", "encoding": "base64", "content": encoded, "sha": current.sha})
	case http.MethodPut:
		if payload.Branch != testBranch || payload.Message == "" {
			f.mu.Unlock()
			f.t.Errorf("PUT branch/message missing: %#v", payload)
			w.WriteHeader(422)
			return
		}
		if (exists && current.sha != payload.SHA) || (!exists && payload.SHA != "") {
			f.mu.Unlock()
			w.WriteHeader(409)
			_, _ = io.WriteString(w, `{"message":"sha does not match"}`)
			return
		}
		current = storedFile{data: append([]byte(nil), observation.Content...), sha: fileSHA(observation.Content)}
		f.files[observation.Path] = current
		commit := fileSHA([]byte(fmt.Sprintf("commit %d %s", len(f.requests), current.sha)))
		f.mu.Unlock()
		if afterPut != nil && afterPut(w, r) {
			return
		}
		if !exists {
			w.WriteHeader(201)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"content": map[string]string{"sha": current.sha}, "commit": map[string]string{"sha": commit}})
	default:
		f.mu.Unlock()
		w.WriteHeader(405)
	}
}

func (f *contentsServer) setBefore(h func(http.ResponseWriter, *http.Request) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.before = h
}
func (f *contentsServer) setAfterPut(h func(http.ResponseWriter, *http.Request) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.afterPut = h
}
func (f *contentsServer) snapshot() []observedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]observedRequest(nil), f.requests...)
}
func (f *contentsServer) puts() []observedRequest {
	var result []observedRequest
	for _, r := range f.snapshot() {
		if r.Method == http.MethodPut {
			result = append(result, r)
		}
	}
	return result
}
func (f *contentsServer) content(path string) storedFile {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.files[path]
}

func fixture(t *testing.T) (*Repository, *contentsServer, func()) {
	t.Helper()
	f := newContentsServer(t)
	r, err := New(Config{Owner: "example", Repository: "forum", Branch: testBranch, SiteURL: "https://example.github.io/forum/",
		Token: testToken, AuthorKey: bytes.Repeat([]byte{0x45}, 32), APIBaseURL: f.server.URL})
	if err != nil {
		t.Fatal(err)
	}
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC)
	r.now = func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now }
	advance := func() { clockMu.Lock(); defer clockMu.Unlock(); now = now.Add(6 * time.Second) }
	return r, f, advance
}

func alice() Actor { return Actor{ID: "lmm-account-42", Name: "Alice"} }
func assertCode(t *testing.T, err error, expected string) {
	t.Helper()
	var got *Error
	if !errors.As(err, &got) || got.Code != expected {
		t.Fatalf("want error %s, got %v", expected, err)
	}
}
func createTestPost(t *testing.T, r *Repository) Receipt {
	t.Helper()
	got, err := r.CreatePost(context.Background(), alice(), testPostID, "A real post", "# Hello\n\n正文 **Markdown**")
	if err != nil {
		t.Fatal(err)
	}
	return got
}
func handler(t *testing.T, r *Repository, authenticated bool) http.Handler {
	t.Helper()
	h, err := NewHandler(r, func(context.Context, *http.Request) (Actor, error) {
		if !authenticated {
			return Actor{}, ErrUnauthorized
		}
		return alice(), nil
	}, testOrigin)
	if err != nil {
		t.Fatal(err)
	}
	return h
}
func requestJSON(h http.Handler, method, path, body, origin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestPostAndCommentCommitIdentityAndIdempotency(t *testing.T) {
	r, f, advance := fixture(t)
	first := createTestPost(t, r)
	if first.Replayed || first.Published || first.CommitSHA == "" || first.BlobSHA == "" {
		t.Fatalf("invalid commit receipt: %#v", first)
	}
	path := "content/posts/" + testPostID + ".md"
	if first.Path != path || !strings.HasSuffix(first.CommitURL, "/commit/"+first.CommitSHA) {
		t.Fatalf("invalid commit path/URL: %#v", first)
	}
	stored := f.content(path)
	parts := strings.SplitN(string(stored.data), "\n", 4)
	var metadata Metadata
	if len(parts) != 4 || parts[0] != "---" || parts[2] != "---" || json.Unmarshal([]byte(parts[1]), &metadata) != nil {
		t.Fatalf("bad Markdown record: %q", stored.data)
	}
	if metadata.ID != testPostID || metadata.Author.ID == alice().ID || metadata.Author.Name != "Alice" || metadata.Title != "A real post" || parts[3] != "# Hello\n\n正文 **Markdown**" {
		t.Fatalf("unexpected record: %#v %q", metadata, parts[3])
	}
	replay, err := r.CreatePost(context.Background(), alice(), testPostID, "A real post", parts[3])
	if err != nil || !replay.Replayed || replay.BlobSHA != stored.sha {
		t.Fatalf("post replay: %#v %v", replay, err)
	}
	_, err = r.CreatePost(context.Background(), Actor{ID: "other-account", Name: "Mallory"}, testPostID, "A real post", parts[3])
	assertCode(t, err, "CONTENT_CONFLICT")
	_, err = r.CreatePost(context.Background(), alice(), testPostID, "A real post", "different body")
	assertCode(t, err, "CONTENT_CONFLICT")
	if len(f.puts()) != 1 {
		t.Fatalf("idempotent/conflicting posts changed Git: %d PUTs", len(f.puts()))
	}
	advance()
	comment, err := r.CreateComment(context.Background(), alice(), testPostID, testCommentID, "A comment\nwith two lines")
	if err != nil || comment.Replayed {
		t.Fatalf("comment creation: %#v %v", comment, err)
	}
	commentAgain, err := r.CreateComment(context.Background(), alice(), testPostID, testCommentID, "A comment\nwith two lines")
	if err != nil || !commentAgain.Replayed {
		t.Fatalf("comment replay: %#v %v", commentAgain, err)
	}
	_, err = r.CreateComment(context.Background(), Actor{ID: "other-account", Name: "Mallory"}, testPostID, testCommentID, "A comment\nwith two lines")
	assertCode(t, err, "CONTENT_CONFLICT")
	_, err = r.CreateComment(context.Background(), alice(), testPostID, testCommentID, "different comment")
	assertCode(t, err, "CONTENT_CONFLICT")
	if len(f.puts()) != 2 {
		t.Fatalf("comment retries changed Git: %d PUTs", len(f.puts()))
	}
	for _, put := range f.puts() {
		if put.SHA != "" || put.Branch != testBranch {
			t.Fatalf("create used wrong SHA/branch: %#v", put)
		}
	}
	_, err = r.CreateComment(context.Background(), alice(), "bcbb83ba-36a4-47bd-97c5-8c5a81939314", testCommentID, "orphan")
	assertCode(t, err, "POST_NOT_FOUND")
	if len(f.puts()) != 2 {
		t.Fatal("missing parent created a comment")
	}
}

func TestLikeUsesDesiredStateAndCurrentBlobSHA(t *testing.T) {
	r, f, advance := fixture(t)
	createTestPost(t, r)
	advance()
	first, err := r.SetLike(context.Background(), alice(), testPostID, true)
	if err != nil {
		t.Fatal(err)
	}
	again, err := r.SetLike(context.Background(), alice(), testPostID, true)
	if err != nil || !again.Replayed || len(f.puts()) != 2 {
		t.Fatalf("like retry toggled or rewrote: %#v %v", again, err)
	}
	state, err := r.Context(context.Background(), alice(), testPostID)
	if err != nil || !state.Liked {
		t.Fatalf("like not visible: %#v %v", state, err)
	}
	advance()
	removed, err := r.SetLike(context.Background(), alice(), testPostID, false)
	if err != nil {
		t.Fatal(err)
	}
	puts := f.puts()
	if len(puts) != 3 || puts[2].SHA != first.BlobSHA || puts[2].Branch != testBranch {
		t.Fatalf("like update lost optimistic SHA: %#v", puts)
	}
	var persisted struct {
		Liked    bool
		AuthorID string `json:"author_id"`
		PostID   string `json:"post_id"`
	}
	if json.Unmarshal(f.content(removed.Path).data, &persisted) != nil || persisted.Liked || persisted.PostID != testPostID || persisted.AuthorID == alice().ID {
		t.Fatalf("bad like record: %#v", persisted)
	}
	again, err = r.SetLike(context.Background(), alice(), testPostID, false)
	if err != nil || !again.Replayed || len(f.puts()) != 3 {
		t.Fatalf("unlike retry changed state: %#v %v", again, err)
	}
}

func TestAcceptedWritesWithLostResponseAreNotAutomaticallyRepeated(t *testing.T) {
	for _, failure := range []string{"gateway", "malformed", "disconnect"} {
		t.Run(failure, func(t *testing.T) {
			r, f, _ := fixture(t)
			f.setAfterPut(func(w http.ResponseWriter, r *http.Request) bool {
				switch failure {
				case "gateway":
					w.WriteHeader(502)
					_, _ = io.WriteString(w, `{"message":"gateway timeout"}`)
				case "malformed":
					w.WriteHeader(201)
					_, _ = io.WriteString(w, `{"commit":`)
				case "disconnect":
					c, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
					} else {
						_ = c.Close()
					}
				}
				return true
			})
			_, err := r.CreatePost(context.Background(), alice(), testPostID, "Title", "Stored before lost reply")
			assertCode(t, err, "COMMIT_UNCERTAIN")
			if len(f.puts()) != 1 {
				t.Fatalf("automatic PUT retry: %d", len(f.puts()))
			}
			f.setAfterPut(nil)
			retry, err := r.CreatePost(context.Background(), alice(), testPostID, "Title", "Stored before lost reply")
			if err != nil || !retry.Replayed || len(f.puts()) != 1 {
				t.Fatalf("explicit retry failed to reconcile stored content: %#v %v", retry, err)
			}
		})
	}
}

func TestRateLimitStopsFurtherUpstreamRequests(t *testing.T) {
	for _, status := range []int{403, 429} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			r, f, _ := fixture(t)
			f.setBefore(func(w http.ResponseWriter, _ *http.Request) bool {
				w.Header().Set("Retry-After", "120")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"message":"secondary rate limit"}`)
				return true
			})
			h := handler(t, r, true)
			body := fmt.Sprintf(`{"id":%q,"title":"Title","body":"body"}`, testPostID)
			first := requestJSON(h, "POST", "/posts", body, testOrigin)
			if first.Code != 429 || first.Header().Get("Retry-After") == "" {
				t.Fatalf("lost upstream limit: %d %s %s", first.Code, first.Header(), first.Body)
			}
			second := requestJSON(h, "POST", "/posts", body, testOrigin)
			read := requestJSON(h, "GET", "/context?post="+testPostID, "", "")
			if second.Code != 429 || read.Code != 429 {
				t.Fatalf("backoff not exposed: write=%d read=%d", second.Code, read.Code)
			}
			if got := len(f.snapshot()); got != 1 {
				t.Fatalf("sent %d upstream requests during Retry-After; want 1", got)
			}
		})
	}
}

func TestHTTPRejectsUntrustedInputBeforeGitHub(t *testing.T) {
	valid := fmt.Sprintf(`{"id":%q,"title":"Title","body":"body"}`, testPostID)
	cases := []struct {
		name, method, path, body, origin string
		authenticated                    bool
		status                           int
	}{
		{"unauthenticated", "POST", "/posts", valid, testOrigin, false, 401},
		{"missing_origin", "POST", "/posts", valid, "", true, 403},
		{"wrong_origin", "POST", "/posts", valid, "https://attacker.example", true, 403},
		{"unknown_field", "POST", "/posts", strings.TrimSuffix(valid, "}") + `,"extra":1}`, testOrigin, true, 400},
		{"forged_author", "POST", "/posts", strings.TrimSuffix(valid, "}") + `,"author":{"id":"victim"}}`, testOrigin, true, 400},
		{"second_json_value", "POST", "/posts", valid + ` {}`, testOrigin, true, 400},
		{"missing_like_state", "PUT", "/posts/" + testPostID + "/like", `{}`, testOrigin, true, 400},
		{"null_like_state", "PUT", "/posts/" + testPostID + "/like", `{"liked":null}`, testOrigin, true, 400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, f, _ := fixture(t)
			got := requestJSON(handler(t, r, tc.authenticated), tc.method, tc.path, tc.body, tc.origin)
			if got.Code != tc.status {
				t.Fatalf("got %d: %s; want %d", got.Code, got.Body, tc.status)
			}
			if got.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("auth response can be cached: %v", got.Header())
			}
			if len(f.snapshot()) != 0 {
				t.Fatal("rejected request reached GitHub")
			}
		})
	}
	t.Run("duplicate_origin", func(t *testing.T) {
		r, f, _ := fixture(t)
		req := httptest.NewRequest("POST", "/posts", strings.NewReader(valid))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Add("Origin", testOrigin)
		req.Header.Add("Origin", testOrigin)
		w := httptest.NewRecorder()
		handler(t, r, true).ServeHTTP(w, req)
		if w.Code != 403 || len(f.snapshot()) != 0 {
			t.Fatalf("duplicate Origin accepted: %d", w.Code)
		}
	})
	t.Run("authenticated_context_not_cached", func(t *testing.T) {
		r, f, _ := fixture(t)
		got := requestJSON(handler(t, r, true), "GET", "/context", "", "")
		if got.Code != 200 || got.Header().Get("Cache-Control") != "no-store" || strings.Contains(got.Body.String(), alice().ID) {
			t.Fatalf("private context response: %d %s", got.Code, got.Body)
		}
		if len(f.snapshot()) != 0 {
			t.Fatal("empty context unnecessarily fetched GitHub")
		}
	})
}

func TestBodyLimitAppliesToDecodedMarkdownBytes(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"exact_ascii", strings.Repeat("a", MaxBodyBytes), 200},
		{"exact_escaped", strings.Repeat("\"", MaxBodyBytes), 200},
		{"escaped_newlines", "x" + strings.Repeat("\n", MaxBodyBytes-1), 200},
		{"too_many_bytes", strings.Repeat("a", MaxBodyBytes+1), 400},
		{"unicode_byte_limit", strings.Repeat("中", MaxBodyBytes/3+1), 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, f, _ := fixture(t)
			body, _ := json.Marshal(map[string]string{"id": testPostID, "title": "Title", "body": tc.body})
			got := requestJSON(handler(t, r, true), "POST", "/posts", string(body), testOrigin)
			if got.Code != tc.status {
				t.Fatalf("decoded=%d bytes wire=%d bytes: got %d %s, want %d", len(tc.body), len(body), got.Code, got.Body, tc.status)
			}
			if tc.status == 200 {
				stored := f.content("content/posts/" + testPostID + ".md")
				parts := strings.SplitN(string(stored.data), "\n", 4)
				if len(parts) != 4 || parts[3] != tc.body {
					t.Fatal("Markdown changed in transit")
				}
			} else if len(f.snapshot()) != 0 {
				t.Fatal("oversized body reached GitHub")
			}
		})
	}
}

func TestGitHubRedirectDoesNotDiscloseToken(t *testing.T) {
	r, f, _ := fixture(t)
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		leaked.Add(1)
		t.Errorf("redirect reached other server with auth %q", req.Header.Get("Authorization"))
	}))
	defer other.Close()
	f.setBefore(func(w http.ResponseWriter, req *http.Request) bool {
		http.Redirect(w, req, other.URL+"/collect", http.StatusTemporaryRedirect)
		return true
	})
	_, err := r.CreatePost(context.Background(), alice(), testPostID, "Title", "body")
	assertCode(t, err, "GITHUB_UNAVAILABLE")
	if leaked.Load() != 0 || len(f.puts()) != 0 {
		t.Fatal("followed GitHub redirect")
	}
}

func TestClientCancellationReachesActiveUpstreamRequest(t *testing.T) {
	for _, phase := range []string{"GET", "PUT"} {
		t.Run(phase, func(t *testing.T) {
			r, f, _ := fixture(t)
			started, cancelled := make(chan struct{}), make(chan struct{})
			stall := func(w http.ResponseWriter, req *http.Request) bool {
				close(started)
				select {
				case <-req.Context().Done():
					close(cancelled)
				case <-time.After(3 * time.Second):
					t.Error("upstream request did not observe cancellation")
				}
				return true
			}
			if phase == "GET" {
				f.setBefore(stall)
			} else {
				f.setAfterPut(stall)
			}
			host := httptest.NewServer(handler(t, r, true))
			defer host.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			body := fmt.Sprintf(`{"id":%q,"title":"Title","body":"body"}`, testPostID)
			req, err := http.NewRequestWithContext(ctx, "POST", host.URL+"/posts", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Origin", testOrigin)
			req.Header.Set("Content-Type", "application/json")
			done := make(chan error, 1)
			go func() {
				response, err := host.Client().Do(req)
				if response != nil {
					_ = response.Body.Close()
				}
				done <- err
			}()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("upstream request did not start")
			}
			cancel()
			select {
			case <-cancelled:
			case <-time.After(2 * time.Second):
				t.Fatal("upstream request was not cancelled")
			}
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("client cancellation error: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("cancelled client blocked")
			}
			wantPuts := 0
			if phase == "PUT" {
				wantPuts = 1
			}
			if len(f.puts()) != wantPuts {
				t.Fatalf("unexpected PUT retry after cancellation: %d", len(f.puts()))
			}
		})
	}
}
