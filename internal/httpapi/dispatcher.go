package httpapi

import (
	"net/http"
	"sync"

	"github.com/go-chi/chi/v5"
)

// Dispatcher replaces the setup-only fallback when a prepared database becomes ready.
// In-flight requests keep the handler they started with.
type Dispatcher struct {
	mu      sync.RWMutex
	handler http.Handler
}

func NewDispatcher() *Dispatcher {
	r := chi.NewRouter()
	r.Get("/api/auth/public-config", func(w http.ResponseWriter, _ *http.Request) {
		writeSuccessJSON(w, http.StatusOK, publicAuthConfigResponse{})
	})
	r.NotFound(func(w http.ResponseWriter, r *http.Request) { writeError(w, r, CodeSetupRequired) })
	return &Dispatcher{handler: r}
}
func (d *Dispatcher) Publish(handler http.Handler) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.handler = handler
}
func (d *Dispatcher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.RLock()
	handler := d.handler
	d.mu.RUnlock()
	handler.ServeHTTP(w, r)
}
