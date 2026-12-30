package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shankywho/turf/backend/internal/game"
	"github.com/shankywho/turf/backend/internal/session"
)

const maxPatchMeBodyBytes = 4096

// SessionStore is the minimal session interface required by HTTP handlers.
type SessionStore interface {
	CreateAnonymous(ctx context.Context) (session.User, string, error)
	GetByToken(ctx context.Context, rawToken string) (session.User, error)
	UpdateDisplayName(ctx context.Context, userID uuid.UUID, sanitizedName string) (session.User, error)
}

// Pinger abstracts dependency health checks for /readyz.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Handlers groups HTTP route handlers and their minimal dependencies.
type Handlers struct {
	sessions SessionStore
	pg       Pinger
	redis    Pinger
	logger   *slog.Logger
}

// NewHandlers constructs Handlers.
func NewHandlers(sessions SessionStore, pg Pinger, redis Pinger, logger *slog.Logger) *Handlers {
	return &Handlers{
		sessions: sessions,
		pg:       pg,
		redis:    redis,
		logger:   logger,
	}
}

// RouterConfig configures middleware for NewRouter.
type RouterConfig struct {
	AllowedOrigins        []string
	TrustProxy            bool
	RateLimitSessionPerMin int
	RateLimiter           RateLimitCounter
	Logger                *slog.Logger
}

// NewRouter builds the chi router with logging, recovery, strict CORS, probes, and session routes.
func NewRouter(h *Handlers, cfg RouterConfig) http.Handler {
	r := chi.NewRouter()
	r.Use(Recoverer(cfg.Logger))
	r.Use(RequestLogger(cfg.Logger))
	r.Use(StrictCORS(cfg.AllowedOrigins))

	r.Get("/healthz", h.Healthz)
	r.Get("/readyz", h.Readyz)

	r.Route("/api", func(api chi.Router) {
		api.With(RateLimitSession(cfg.RateLimiter, cfg.RateLimitSessionPerMin, time.Minute, cfg.TrustProxy, cfg.Logger)).
			Post("/session", h.CreateSession)

		api.Group(func(authed chi.Router) {
			authed.Use(BearerAuth(h.sessions))
			authed.Get("/me", h.GetMe)
			authed.Patch("/me", h.PatchMe)
		})
	})

	return r
}

// Healthz handles GET /healthz (liveness probe only).
func (h *Handlers) Healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status": "ok",
	})
}

// Readyz handles GET /readyz by pinging Postgres and Redis with a 2s timeout.
func (h *Handlers) Readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	pgStatus := "ok"
	redisStatus := "ok"
	ready := true

	if h.pg == nil || h.pg.Ping(ctx) != nil {
		pgStatus = "error"
		ready = false
	}
	if h.redis == nil || h.redis.Ping(ctx) != nil {
		redisStatus = "error"
		ready = false
	}

	statusCode := http.StatusOK
	overall := "ready"
	if !ready {
		statusCode = http.StatusServiceUnavailable
		overall = "unavailable"
	}

	writeJSON(w, statusCode, map[string]string{
		"status":   overall,
		"postgres": pgStatus,
		"redis":    redisStatus,
	})
}

// CreateSession handles POST /api/session.
func (h *Handlers) CreateSession(w http.ResponseWriter, r *http.Request) {
	user, rawToken, err := h.sessions.CreateAnonymous(r.Context())
	if err != nil {
		if h.logger != nil {
			h.logger.Error("failed to create anonymous session", "error", err)
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "failed to create session",
		})
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"user":  user,
		"token": rawToken,
	})
}

// GetMe handles GET /api/me.
func (h *Handlers) GetMe(w http.ResponseWriter, r *http.Request) {
	user, ok := userFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{
			"error": "unauthorized",
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"user": user,
	})
}

type patchMeRequest struct {
	DisplayName string `json:"displayName"`
}

// PatchMe handles PATCH /api/me with strict JSON decoding and display name sanitization.
func (h *Handlers) PatchMe(w http.ResponseWriter, r *http.Request) {
	user, ok := userFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{
			"error": "unauthorized",
		})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxPatchMeBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	var req patchMeRequest
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "request body exceeds 4KB limit",
			})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "invalid JSON payload",
		})
		return
	}

	// Reject trailing garbage after the first JSON object.
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "invalid JSON payload",
		})
		return
	}

	sanitized, err := game.SanitizeDisplayName(req.DisplayName)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": err.Error(),
		})
		return
	}

	updated, err := h.sessions.UpdateDisplayName(r.Context(), user.ID, sanitized)
	if err != nil {
		if errors.Is(err, session.ErrNotFound) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{
				"error": "invalid session",
			})
			return
		}
		if h.logger != nil {
			h.logger.Error("failed to update display name", "error", err)
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "failed to update profile",
		})
		return
	}

	// Phase 2: publish profile_updated over EventBus

	writeJSON(w, http.StatusOK, map[string]any{
		"user": updated,
	})
}
