package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shankywho/turf/backend/internal/game"
	"github.com/shankywho/turf/backend/internal/protocol"
	"github.com/shankywho/turf/backend/internal/session"
)

const maxPatchMeBodyBytes = 4096

// SessionStore is the minimal session interface required by HTTP handlers.
type SessionStore interface {
	CreateAnonymous(ctx context.Context) (session.User, string, error)
	GetByToken(ctx context.Context, rawToken string) (session.User, error)
	UpdateDisplayName(ctx context.Context, userID uuid.UUID, sanitizedName string) (session.User, error)
}

// EventsStore provides ordered event catch-up queries for GET /api/events.
type EventsStore interface {
	LoadEventsSince(ctx context.Context, sinceSeq int64) (game.EventsPage, error)
}

// EventPublisher publishes internal BusEvents (e.g., profile_updated).
type EventPublisher interface {
	Publish(ctx context.Context, ev protocol.BusEvent) error
}

// Pinger abstracts dependency health checks for /readyz.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Handlers groups HTTP route handlers and their minimal dependencies.
type Handlers struct {
	sessions   SessionStore
	events     EventsStore
	bus        EventPublisher
	isBusReady func() bool
	pg         Pinger
	redis      Pinger
	logger     *slog.Logger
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

// SetEventsStore wires the optional events store for GET /api/events.
func (h *Handlers) SetEventsStore(events EventsStore) {
	h.events = events
}

// SetEventBus wires the optional Pub/Sub publisher and readiness check.
func (h *Handlers) SetEventBus(pub EventPublisher, isReady func() bool) {
	h.bus = pub
	h.isBusReady = isReady
}

// RouterConfig configures middleware for NewRouter.
type RouterConfig struct {
	AllowedOrigins        []string
	TrustProxy            bool
	RateLimitSessionPerMin int
	RateLimiter           RateLimitCounter
	WSHandler             http.HandlerFunc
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

	if cfg.WSHandler != nil {
		// WS authenticates via first frame and checks Origin inside the WS handler.
		r.Get("/ws", cfg.WSHandler)
	}

	r.Route("/api", func(api chi.Router) {
		api.With(RateLimitSession(cfg.RateLimiter, cfg.RateLimitSessionPerMin, time.Minute, cfg.TrustProxy, cfg.Logger)).
			Post("/session", h.CreateSession)

		api.Get("/events", h.GetEvents)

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
	busStatus := "ok"
	ready := true

	if h.pg == nil || h.pg.Ping(ctx) != nil {
		pgStatus = "error"
		ready = false
	}
	if h.redis == nil || h.redis.Ping(ctx) != nil {
		redisStatus = "error"
		ready = false
	}
	if h.isBusReady != nil && !h.isBusReady() {
		busStatus = "unavailable"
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
		"bus":      busStatus,
	})
}

// GetEvents handles GET /api/events?since=<seq> for bounded delta catch-up.
func (h *Handlers) GetEvents(w http.ResponseWriter, r *http.Request) {
	if h.events == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "events store unavailable",
		})
		return
	}

	sinceRaw := r.URL.Query().Get("since")
	if sinceRaw == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "missing since query parameter",
		})
		return
	}
	sinceSeq, err := strconv.ParseInt(sinceRaw, 10, 64)
	if err != nil || sinceSeq < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "since must be a non-negative integer",
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	page, err := h.events.LoadEventsSince(ctx, sinceSeq)
	if err != nil {
		if errors.Is(err, game.ErrResyncRequired) {
			writeJSON(w, http.StatusGone, map[string]any{
				"error":          "resync_required",
				"resyncRequired": true,
				"currentSeq":     page.CurrentSeq,
			})
			return
		}
		if h.logger != nil {
			h.logger.Error("failed to load events", "error", err, "since", sinceSeq)
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "failed to load events",
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"currentSeq":   page.CurrentSeq,
		"serverTimeMs": page.ServerTimeMs,
		"events":       page.Events,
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

	if h.bus != nil {
		msg := protocol.ProfileUpdatedMessage{
			Type: protocol.TypeProfileUpdated,
			User: protocol.UserDTO{
				ID:          updated.ID.String(),
				DisplayName: updated.DisplayName,
				Color:       updated.ColorHex,
			},
		}
		if ev, evErr := protocol.NewBusEvent(protocol.BusKindProfileUpdated, 0, msg); evErr == nil {
			pubCtx, pubCancel := context.WithTimeout(context.Background(), 2*time.Second)
			if pubErr := h.bus.Publish(pubCtx, ev); pubErr != nil && h.logger != nil {
				h.logger.Warn("failed to publish profile_updated event", "error", pubErr, "user_id", updated.ID)
			}
			pubCancel()
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"user": updated,
	})
}
