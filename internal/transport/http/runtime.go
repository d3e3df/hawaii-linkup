package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	domainerrors "hawaii-linkup/internal/domain/errors"
)

type Runtime struct {
	Ready   func() error
	Acquire func(context.Context) (release func(), err error)
	Budget  time.Duration
}

func WithRuntime(runtime Runtime) Option {
	return func(h *Handler) {
		h.runtime = runtime
	}
}

func (h *Handler) ready(w http.ResponseWriter, r *http.Request) {
	if h.runtime.Ready != nil {
		if err := h.runtime.Ready(); err != nil {
			h.writeError(w, r, err)
			return
		}
	}
	h.health(w, r)
}

func (h *Handler) business(next http.HandlerFunc) http.Handler {
	if h.runtime.Acquire == nil {
		return h.withIdentity(next)
	}
	return h.withIdentity(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.admit(w, r, next)
	}))
}

func (h *Handler) admit(w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
	ctx, cancel := context.WithTimeout(r.Context(), h.runtime.Budget)
	defer cancel()
	if err := h.runtime.Ready(); err != nil {
		h.writeError(w, r, err)
		return
	}
	release, err := h.runtime.Acquire(ctx)
	if err != nil {
		if errors.Is(err, domainerrors.ErrOverloaded) {
			w.Header().Set("Retry-After", "1")
		}
		h.writeError(w, r, requestError(ctx, err))
		return
	}
	defer release()
	if err := h.runtime.Ready(); err != nil {
		h.writeError(w, r, err)
		return
	}
	deadline, _ := ctx.Deadline()
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(deadline); err == nil {
		defer func() { _ = controller.SetReadDeadline(time.Time{}) }()
	}
	next(w, r.WithContext(ctx))
}
