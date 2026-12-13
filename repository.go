// Copyright (C) 2026 LIghtJUNction. SPDX-License-Identifier: AGPL-3.0-or-later.
package gitforum

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const MaxBodyBytes = 64 << 10

var (
	uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	shaPattern  = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
)

type Error struct {
	Code       string
	Status     int
	RetryAfter int
}

func (e *Error) Error() string { return e.Code }

var (
	ErrInvalid      = &Error{Code: "INVALID_INPUT", Status: 400}
	ErrUnauthorized = &Error{Code: "UNAUTHORIZED", Status: 401}
	ErrForbidden    = &Error{Code: "FORBIDDEN", Status: 403}
	ErrNotFound     = &Error{Code: "POST_NOT_FOUND", Status: 404}
	ErrConflict     = &Error{Code: "CONTENT_CONFLICT", Status: 409}
	ErrRejected     = &Error{Code: "GITHUB_REJECTED", Status: 422}
	ErrUnavailable  = &Error{Code: "GITHUB_UNAVAILABLE", Status: 502}
	ErrUncertain    = &Error{Code: "COMMIT_UNCERTAIN", Status: 503}
)

// Actor is supplied by the authenticated host, never decoded from an HTTP body.
type Actor struct {
	CanModerate bool   `json:"-"`
	ID          string `json:"id"`
	Name        string `json:"name"`
}

type Config struct {
	Owner      string
	Repository string
	Branch     string
	SiteURL    string
	Token      string
	AuthorKey  []byte
	APIBaseURL string
	HTTPClient *http.Client
}

type Repository struct {
	owner, repository, branch, siteURL, token, apiBase string
	authorKey                                          []byte
	client                                             *http.Client
	writeGate                                          chan struct{}
	mu                                                 sync.Mutex
	nextWrite, resetAt, blockedUntil                   time.Time
	writes                                             int
	actors                                             map[string]time.Time
	now                                                func() time.Time
}

type Receipt struct {
	Path       string `json:"path"`
	ContentURL string `json:"content_url"`
	CommitURL  string `json:"commit_url,omitempty"`
	CommitSHA  string `json:"commit_sha,omitempty"`
	BlobSHA    string `json:"blob_sha"`
	Replayed   bool   `json:"replayed"`
	Published  bool   `json:"published"`
}

type Metadata struct {
	Status      string `json:"status,omitempty"`
	DuplicateOf string `json:"duplicate_of,omitempty"`
	ModeratedAt string `json:"moderated_at,omitempty"`
	ModeratedBy string `json:"moderated_by,omitempty"`
	Schema      int    `json:"schema"`
	ID          string `json:"id"`
	Author      Actor  `json:"author"`
	CreatedAt   string `json:"created_at"`
	Title       string `json:"title,omitempty"`
	PostID      string `json:"post_id,omitempty"`
}
type record struct {
	Metadata
	Body string
}
type like struct {
	Schema   int    `json:"schema"`
	PostID   string `json:"post_id"`
	AuthorID string `json:"author_id"`
	Liked    bool   `json:"liked"`
}
type blob struct {
	SHA     string
	Content []byte
}

func validText(s string, limit int, multiline bool) bool {
	if !utf8.ValidString(s) || strings.TrimSpace(s) == "" || utf8.RuneCountInString(s) > limit {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\t' || r == '\r')) {
			return false
		}
	}
	return true
}

func New(cfg Config) (*Repository, error) {
	if !namePattern.MatchString(cfg.Owner) || !namePattern.MatchString(cfg.Repository) ||
		cfg.Branch == "" || len(cfg.Branch) > 200 || strings.ContainsAny(cfg.Branch, "\x00\r\n") ||
		len(cfg.Token) < 20 || len(cfg.Token) > 4096 || strings.ContainsAny(cfg.Token, "\r\n") ||
		len(cfg.AuthorKey) != 32 {
		return nil, ErrInvalid
	}
	site, err := url.Parse(cfg.SiteURL)
	if err != nil || site.Scheme != "https" || site.Host == "" || site.User != nil || site.RawQuery != "" || site.Fragment != "" {
		return nil, ErrInvalid
	}
	base := cfg.APIBaseURL
	if base == "" {
		base = "https://api.github.com"
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) {
		return nil, ErrInvalid
	}
	client := &http.Client{Timeout: 20 * time.Second}
	if cfg.HTTPClient != nil {
		*client = *cfg.HTTPClient
		client.Timeout = 20 * time.Second
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Repository{
		owner: cfg.Owner, repository: cfg.Repository, branch: cfg.Branch,
		siteURL: strings.TrimRight(cfg.SiteURL, "/") + "/", token: cfg.Token,
		apiBase: strings.TrimRight(base, "/"), authorKey: append([]byte(nil), cfg.AuthorKey...),
		client: client, writeGate: make(chan struct{}, 1), actors: make(map[string]time.Time), now: time.Now,
	}, nil
}

func (r *Repository) PublicAuthor(actor Actor) (Actor, error) {
	if !validText(actor.ID, 256, false) || (actor.Name != "" && !validText(actor.Name, 80, false)) {
		return Actor{}, ErrUnauthorized
	}
	mac := hmac.New(sha256.New, r.authorKey)
	_, _ = mac.Write([]byte("gitforum-author-v1\x00" + actor.ID))
	id := hex.EncodeToString(mac.Sum(nil))
	name := actor.Name
	if name == "" {
		name = "member-" + id[:10]
	}
	return Actor{ID: id, Name: name}, nil
}

func (r *Repository) RepositoryURL() string {
	return "https://github.com/" + r.owner + "/" + r.repository
}
func (r *Repository) SiteURL() string { return r.siteURL }
func (r *Repository) contentURL(path string) string {
	return r.RepositoryURL() + "/blob/" + url.PathEscape(r.branch) + "/" + path
}

func (r *Repository) request(ctx context.Context, method, path string, payload any) (*http.Response, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, ErrInvalid
		}
		body = bytes.NewReader(raw)
	}
	target := r.apiBase + "/repos/" + r.owner + "/" + r.repository + "/contents/" + path
	if method == http.MethodGet {
		target += "?ref=" + url.QueryEscape(r.branch)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, ErrInvalid
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "gitforum")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return r.client.Do(req)
}

func limitedBody(response *http.Response) ([]byte, error) {
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, (256<<10)+1))
	if err != nil || len(raw) > 256<<10 {
		return nil, ErrUnavailable
	}
	return raw, nil
}

func (r *Repository) upstreamError(response *http.Response, raw []byte, writing bool) error {
	if response.StatusCode == 429 ||
		(response.StatusCode == 403 && (response.Header.Get("Retry-After") != "" ||
			response.Header.Get("X-RateLimit-Remaining") == "0" ||
			bytes.Contains(bytes.ToLower(raw), []byte("rate limit")) ||
			bytes.Contains(bytes.ToLower(raw), []byte("abuse")))) {
		now := r.now()
		until := now.Add(time.Minute)
		if seconds, err := strconv.Atoi(response.Header.Get("Retry-After")); err == nil && seconds > 0 && seconds <= 86400 {
			until = now.Add(time.Duration(seconds) * time.Second)
		} else if date, err := http.ParseTime(response.Header.Get("Retry-After")); err == nil && date.After(now) {
			until = date
		}
		if response.Header.Get("X-RateLimit-Remaining") == "0" {
			if reset, err := strconv.ParseInt(response.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && time.Unix(reset, 0).After(until) {
				until = time.Unix(reset, 0)
			}
		}
		r.mu.Lock()
		if until.After(r.blockedUntil) {
			r.blockedUntil = until
		}
		r.mu.Unlock()
		return &Error{Code: "RATE_LIMITED", Status: 429, RetryAfter: waitSeconds(now, until)}
	}
	if response.StatusCode == 409 {
		return ErrConflict
	}
	if response.StatusCode == 422 {
		return ErrRejected
	}
	if writing && (response.StatusCode >= 500 || response.StatusCode == 408) {
		return ErrUncertain
	}
	return ErrUnavailable
}

func (r *Repository) read(ctx context.Context, path string) (blob, bool, error) {
	r.mu.Lock()
	blockedUntil := r.blockedUntil
	r.mu.Unlock()
	if now := r.now(); blockedUntil.After(now) {
		return blob{}, false, &Error{Code: "RATE_LIMITED", Status: 429, RetryAfter: waitSeconds(now, blockedUntil)}
	}
	response, err := r.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		return blob{}, false, ErrUnavailable
	}
	raw, err := limitedBody(response)
	if err != nil {
		return blob{}, false, err
	}
	if response.StatusCode == 404 {
		return blob{}, false, nil
	}
	if response.StatusCode != 200 {
		return blob{}, false, r.upstreamError(response, raw, false)
	}
	var value struct {
		Type     string
		Encoding string
		Content  string
		SHA      string
	}
	if json.Unmarshal(raw, &value) != nil || value.Type != "file" || value.Encoding != "base64" || !shaPattern.MatchString(value.SHA) {
		return blob{}, false, ErrUnavailable
	}
	content, err := base64.StdEncoding.DecodeString(value.Content)
	if err != nil || len(content) > MaxBodyBytes+4096 || !utf8.Valid(content) {
		return blob{}, false, ErrUnavailable
	}
	return blob{SHA: value.SHA, Content: content}, true, nil
}

func waitSeconds(now, until time.Time) int {
	seconds := int(until.Sub(now).Seconds()) + 1
	if seconds < 1 {
		return 1
	}
	return seconds
}

func (r *Repository) reserveWrite(author string) error {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	until := r.nextWrite
	if r.blockedUntil.After(until) {
		until = r.blockedUntil
	}
	if r.actors[author].After(until) {
		until = r.actors[author]
	}
	if now.After(r.resetAt) || r.resetAt.IsZero() {
		r.resetAt, r.writes = now.Add(time.Hour), 0
	}
	if r.writes >= 480 && r.resetAt.After(until) {
		until = r.resetAt
	}
	if until.After(now) {
		return &Error{Code: "RATE_LIMITED", Status: 429, RetryAfter: waitSeconds(now, until)}
	}
	for id, next := range r.actors {
		if !next.After(now) {
			delete(r.actors, id)
		}
	}
	r.nextWrite = now.Add(time.Second)
	r.actors[author] = now.Add(5 * time.Second)
	r.writes++
	return nil
}

func (r *Repository) put(ctx context.Context, path, sha, author string, content []byte) (Receipt, error) {
	if err := r.reserveWrite(author); err != nil {
		return Receipt{}, err
	}
	identity := map[string]string{"name": "GitForum", "email": "gitforum@users.invalid"}
	payload := map[string]any{
		"message": "forum: update " + path, "branch": r.branch,
		"content": base64.StdEncoding.EncodeToString(content),
		"author":  identity, "committer": identity,
	}
	if sha != "" {
		payload["sha"] = sha
	}
	response, err := r.request(ctx, http.MethodPut, path, payload)
	if err != nil {
		return Receipt{}, ErrUncertain
	}
	raw, err := limitedBody(response)
	if err != nil {
		return Receipt{}, ErrUncertain
	}
	if response.StatusCode != 200 && response.StatusCode != 201 {
		return Receipt{}, r.upstreamError(response, raw, true)
	}
	var result struct {
		Content struct{ SHA string }
		Commit  struct{ SHA string }
	}
	if json.Unmarshal(raw, &result) != nil || !shaPattern.MatchString(result.Content.SHA) || !shaPattern.MatchString(result.Commit.SHA) {
		return Receipt{}, ErrUncertain
	}
	return Receipt{Path: path, ContentURL: r.contentURL(path), BlobSHA: result.Content.SHA,
		CommitSHA: result.Commit.SHA, CommitURL: r.RepositoryURL() + "/commit/" + result.Commit.SHA}, nil
}

func (r *Repository) acquire(ctx context.Context) (func(), error) {
	if ctx.Err() != nil {
		return nil, ErrUnavailable
	}
	select {
	case r.writeGate <- struct{}{}:
		return func() { <-r.writeGate }, nil
	default:
		return nil, &Error{Code: "WRITE_BUSY", Status: 429, RetryAfter: 1}
	}
}

func decodeRecord(raw []byte) (record, error) {
	parts := strings.SplitN(string(raw), "\n", 4)
	if len(parts) != 4 || parts[0] != "---" || parts[2] != "---" {
		return record{}, ErrUnavailable
	}
	var m Metadata
	decoder := json.NewDecoder(strings.NewReader(parts[1]))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&m) != nil || decoder.Decode(new(any)) != io.EOF || m.Schema != 1 || !uuidPattern.MatchString(m.ID) ||
		len(m.Author.ID) != 64 || m.Author.ID != strings.ToLower(m.Author.ID) || !validText(m.Author.Name, 80, false) {
		return record{}, ErrUnavailable
	}
	if _, err := hex.DecodeString(m.Author.ID); err != nil {
		return record{}, ErrUnavailable
	}
	if _, err := time.Parse(time.RFC3339Nano, m.CreatedAt); err != nil || !strings.HasSuffix(m.CreatedAt, "Z") {
		return record{}, ErrUnavailable
	}
	if !validModeration(m) {
		return record{}, ErrUnavailable
	}
	if len(parts[3]) > MaxBodyBytes || !validText(parts[3], MaxBodyBytes, true) {
		return record{}, ErrUnavailable
	}
	return record{Metadata: m, Body: parts[3]}, nil
}

func encodeRecord(value record) []byte {
	meta, _ := json.Marshal(value.Metadata)
	return []byte("---\n" + string(meta) + "\n---\n" + value.Body)
}

func errorDetails(err error) *Error {
	var result *Error
	if errors.As(err, &result) {
		return result
	}
	return ErrUnavailable
}

func (r *Repository) replay(path string, value blob) Receipt {
	return Receipt{Path: path, ContentURL: r.contentURL(path), BlobSHA: value.SHA, Replayed: true}
}

func (r *Repository) String() string {
	return fmt.Sprintf("GitForum(%s/%s@%s)", r.owner, r.repository, r.branch)
}
