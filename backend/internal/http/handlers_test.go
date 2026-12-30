package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shankywho/turf/backend/internal/game"
	"github.com/shankywho/turf/backend/internal/protocol"
	"github.com/shankywho/turf/backend/internal/session"
)

type fakeSessionStore struct {
	users   map[string]session.User // rawToken -> User
	byID    map[uuid.UUID]string    // userID -> rawToken
	nextErr error
}

func newFakeSessionStore() *fakeSessionStore {
	return &fakeSessionStore{
		users: make(map[string]session.User),
		byID:  make(map[uuid.UUID]string),
	}
}

func (f *fakeSessionStore) CreateAnonymous(_ context.Context) (session.User, string, error) {
	if f.nextErr != nil {
		return session.User{}, "", f.nextErr
	}
	id := uuid.New()
	token := "tok-" + id.String()
	u := session.User{
		ID:          id,
		DisplayName: "SwiftFox-01",
		ColorHex:    "#C94A38",
	}
	f.users[token] = u
	f.byID[id] = token
	return u, token, nil
}

func (f *fakeSessionStore) GetByToken(_ context.Context, rawToken string) (session.User, error) {
	u, ok := f.users[rawToken]
	if !ok {
		return session.User{}, session.ErrNotFound
	}
	return u, nil
}

func (f *fakeSessionStore) UpdateDisplayName(_ context.Context, userID uuid.UUID, sanitizedName string) (session.User, error) {
	tok, ok := f.byID[userID]
	if !ok {
		return session.User{}, session.ErrNotFound
	}
	u := f.users[tok]
	u.DisplayName = sanitizedName
	f.users[tok] = u
	return u, nil
}

type fakePinger struct {
	err error
}

func (f fakePinger) Ping(_ context.Context) error {
	return f.err
}

type fakeRateLimiter struct {
	count int64
	err   error
}

func (f *fakeRateLimiter) Increment(_ context.Context, _ string, _ time.Duration) (int64, error) {
	if f.err != nil {
		return 0, f.err
	}
	f.count++
	return f.count, nil
}

func newTestRouter(store *fakeSessionStore, limiter *fakeRateLimiter, pg, redis Pinger) http.Handler {
	h := NewHandlers(store, pg, redis, nil)
	return NewRouter(h, RouterConfig{
		AllowedOrigins:        []string{"http://localhost:5173"},
		TrustProxy:            false,
		RateLimitSessionPerMin: 2,
		RateLimiter:           limiter,
		Logger:                nil,
	})
}

func TestHealthz(t *testing.T) {
	router := newTestRouter(newFakeSessionStore(), &fakeRateLimiter{}, fakePinger{}, fakePinger{})
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if body["status"] != "ok" {
		t.Fatalf("expected status=ok, got %q", body["status"])
	}
}

func TestCORSAllowAndDeny(t *testing.T) {
	router := newTestRouter(newFakeSessionStore(), &fakeRateLimiter{}, fakePinger{}, fakePinger{})

	// Allowed preflight
	req := httptest.NewRequest(http.MethodOptions, "/api/session", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for allowed preflight, got %d", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:5173" {
		t.Fatalf("expected allowed origin header, got %q", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("expected no Access-Control-Allow-Credentials header, got %q", got)
	}

	// Disallowed preflight
	req2 := httptest.NewRequest(http.MethodOptions, "/api/session", nil)
	req2.Header.Set("Origin", "https://evil.example.com")
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed preflight, got %d", rec2.Code)
	}
	if got := rec2.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected no ACAO header for disallowed origin, got %q", got)
	}
}

func TestCreateSessionAndGetMe(t *testing.T) {
	store := newFakeSessionStore()
	router := newTestRouter(store, &fakeRateLimiter{}, fakePinger{}, fakePinger{})

	// GET /api/me without token -> 401
	reqUnauth := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	recUnauth := httptest.NewRecorder()
	router.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", recUnauth.Code)
	}

	// POST /api/session -> 201
	reqCreate := httptest.NewRequest(http.MethodPost, "/api/session", nil)
	recCreate := httptest.NewRecorder()
	router.ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", recCreate.Code, recCreate.Body.String())
	}
	var created struct {
		User  session.User `json:"user"`
		Token string       `json:"token"`
	}
	if err := json.Unmarshal(recCreate.Body.Bytes(), &created); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if created.Token == "" || created.User.ID == uuid.Nil {
		t.Fatalf("expected token and user ID, got %+v", created)
	}

	// GET /api/me with valid Bearer token -> 200
	reqMe := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	reqMe.Header.Set("Authorization", "Bearer "+created.Token)
	recMe := httptest.NewRecorder()
	router.ServeHTTP(recMe, reqMe)
	if recMe.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/me, got %d: %s", recMe.Code, recMe.Body.String())
	}
}

func TestPatchMeValidationAndSanitization(t *testing.T) {
	store := newFakeSessionStore()
	router := newTestRouter(store, &fakeRateLimiter{}, fakePinger{}, fakePinger{})

	u, token, _ := store.CreateAnonymous(context.Background())
	_ = u

	// Valid with bidi override and extra spaces
	payload := `{"displayName":"  A\u202Eda   Lovelace\u200B  "}`
	req := httptest.NewRequest(http.MethodPatch, "/api/me", strings.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		User session.User `json:"user"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if resp.User.DisplayName != "Ada Lovelace" {
		t.Fatalf("expected sanitized name %q, got %q", "Ada Lovelace", resp.User.DisplayName)
	}

	// Blank name -> 400
	reqBlank := httptest.NewRequest(http.MethodPatch, "/api/me", strings.NewReader(`{"displayName":"   "}`))
	reqBlank.Header.Set("Authorization", "Bearer "+token)
	recBlank := httptest.NewRecorder()
	router.ServeHTTP(recBlank, reqBlank)
	if recBlank.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for blank displayName, got %d", recBlank.Code)
	}

	// Unknown field -> 400
	reqUnknown := httptest.NewRequest(http.MethodPatch, "/api/me", strings.NewReader(`{"displayName":"Ok","extra":true}`))
	reqUnknown.Header.Set("Authorization", "Bearer "+token)
	recUnknown := httptest.NewRecorder()
	router.ServeHTTP(recUnknown, reqUnknown)
	if recUnknown.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown field, got %d", recUnknown.Code)
	}

	// Oversized body (>4KB) -> 400
	big := bytes.Repeat([]byte("a"), 5000)
	reqBig := httptest.NewRequest(http.MethodPatch, "/api/me", bytes.NewReader(append([]byte(`{"displayName":"`), append(big, []byte(`"}`)...)...)))
	reqBig.Header.Set("Authorization", "Bearer "+token)
	recBig := httptest.NewRecorder()
	router.ServeHTTP(recBig, reqBig)
	if recBig.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for oversized payload, got %d", recBig.Code)
	}
}

func TestRateLimiter429AndFailClosed503(t *testing.T) {
	limiter := &fakeRateLimiter{}
	router := newTestRouter(newFakeSessionStore(), limiter, fakePinger{}, fakePinger{})

	// First 2 succeed (limit=2)
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/session", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("attempt %d: expected 201, got %d", i+1, rec.Code)
		}
	}

	// 3rd returns 429
	req429 := httptest.NewRequest(http.MethodPost, "/api/session", nil)
	rec429 := httptest.NewRecorder()
	router.ServeHTTP(rec429, req429)
	if rec429.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", rec429.Code)
	}

	// Redis error fails closed with 503
	limiter.err = errors.New("redis down")
	req503 := httptest.NewRequest(http.MethodPost, "/api/session", nil)
	rec503 := httptest.NewRecorder()
	router.ServeHTTP(rec503, req503)
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when rate limiter fails, got %d", rec503.Code)
	}
}

type fakeEventsStore struct {
	page game.EventsPage
	err  error
}

func (f fakeEventsStore) LoadEventsSince(_ context.Context, _ int64) (game.EventsPage, error) {
	return f.page, f.err
}

type fakeEventPublisher struct {
	events []protocol.BusEvent
}

func (f *fakeEventPublisher) Publish(_ context.Context, ev protocol.BusEvent) error {
	f.events = append(f.events, ev)
	return nil
}

func TestGetEventsAndResyncRequired(t *testing.T) {
	h := NewHandlers(newFakeSessionStore(), fakePinger{}, fakePinger{}, nil)
	h.SetEventsStore(fakeEventsStore{
		page: game.EventsPage{
			CurrentSeq:   5,
			ServerTimeMs: 12345,
			Events:       []protocol.DeltaMessage{{Type: protocol.TypeDelta, Seq: 5, BlockID: 1}},
		},
	})
	router := NewRouter(h, RouterConfig{
		AllowedOrigins:         []string{"http://localhost:5173"},
		RateLimitSessionPerMin: 10,
		RateLimiter:            &fakeRateLimiter{},
	})

	// Missing since -> 400
	recMissing := httptest.NewRecorder()
	router.ServeHTTP(recMissing, httptest.NewRequest(http.MethodGet, "/api/events", nil))
	if recMissing.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing since, got %d", recMissing.Code)
	}

	// Negative since -> 400
	recNeg := httptest.NewRecorder()
	router.ServeHTTP(recNeg, httptest.NewRequest(http.MethodGet, "/api/events?since=-5", nil))
	if recNeg.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for negative since, got %d", recNeg.Code)
	}

	// Valid -> 200
	recOK := httptest.NewRecorder()
	router.ServeHTTP(recOK, httptest.NewRequest(http.MethodGet, "/api/events?since=4", nil))
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", recOK.Code, recOK.Body.String())
	}

	// Resync required -> 410 Gone
	h.SetEventsStore(fakeEventsStore{
		page: game.EventsPage{CurrentSeq: 600},
		err:  game.ErrResyncRequired,
	})
	recGone := httptest.NewRecorder()
	router.ServeHTTP(recGone, httptest.NewRequest(http.MethodGet, "/api/events?since=0", nil))
	if recGone.Code != http.StatusGone {
		t.Fatalf("expected 410 Gone, got %d", recGone.Code)
	}
}

func TestPatchMePublishesProfileUpdatedAndReadyzChecksBus(t *testing.T) {
	store := newFakeSessionStore()
	pub := &fakeEventPublisher{}
	busReady := false

	h := NewHandlers(store, fakePinger{}, fakePinger{}, nil)
	h.SetEventBus(pub, func() bool { return busReady })
	router := NewRouter(h, RouterConfig{
		AllowedOrigins:         []string{"http://localhost:5173"},
		RateLimitSessionPerMin: 10,
		RateLimiter:            &fakeRateLimiter{},
	})

	// /readyz -> 503 when bus not ready
	recNotReady := httptest.NewRecorder()
	router.ServeHTTP(recNotReady, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if recNotReady.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when bus unavailable, got %d", recNotReady.Code)
	}

	busReady = true
	recReady := httptest.NewRecorder()
	router.ServeHTTP(recReady, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if recReady.Code != http.StatusOK {
		t.Fatalf("expected 200 when bus ready, got %d", recReady.Code)
	}

	// PATCH /api/me publishes profile_updated
	_, token, _ := store.CreateAnonymous(context.Background())
	req := httptest.NewRequest(http.MethodPatch, "/api/me", strings.NewReader(`{"displayName":"Grace"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if len(pub.events) != 1 || pub.events[0].Kind != protocol.BusKindProfileUpdated {
		t.Fatalf("expected 1 profile_updated bus event, got %+v", pub.events)
	}
}
