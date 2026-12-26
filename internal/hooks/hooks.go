// Package hooks receives what other programs send. It has its own port, so the panel is never published by
// mistake with it.
package hooks

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/Pepebits/crossbits/internal/service"
	"github.com/Pepebits/crossbits/internal/text"
)

const maxBody = 64 << 10

func New(s *service.Service, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /in/{name}", func(w http.ResponseWriter, r *http.Request) {
		status, answer := receive(s, log, w, r)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(answer)
	})
	return mux
}

func receive(s *service.Service, log *slog.Logger, w http.ResponseWriter, r *http.Request) (int, map[string]string) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		return http.StatusRequestEntityTooLarge, map[string]string{"error": "the body is too large"}
	}
	err = s.Receive(r.Context(), r.PathValue("name"), r.Header, body)
	var known *text.Error
	switch {
	case err == nil:
		return http.StatusAccepted, map[string]string{"status": "accepted"}
	case errors.Is(err, service.ErrNotAllowed):
		log.Warn("a webhook was refused", "path", r.URL.Path)
		return http.StatusUnauthorized, map[string]string{"error": err.Error()}
	case errors.As(err, &known):
		log.Warn("a webhook was not understood", "path", r.URL.Path, "error", err)
		return http.StatusUnprocessableEntity, map[string]string{"error": err.Error()}
	}
	log.Error("could not save a webhook", "error", err)
	return http.StatusInternalServerError, map[string]string{"error": "it could not be saved, try again"}
}
