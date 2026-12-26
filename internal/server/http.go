package server

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func serveHTTP(ctx context.Context, cfg config) error {
	handler, cleanup, err := httpHandler(cfg)
	if err != nil {
		return err
	}
	defer cleanup()
	h := cfg.HTTP
	srv := &http.Server{Addr: h.Listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	ctx, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer cancel()
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		drain, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if srv.Shutdown(drain) != nil {
			srv.Close()
		}
	})
	defer func() {
		if !stop() {
			<-done
		}
	}()
	if h.TLSCert != "" {
		err = srv.ListenAndServeTLS(h.TLSCert, h.TLSKey)
	} else {
		err = srv.ListenAndServe()
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func httpHandler(cfg config) (http.Handler, func(), error) {
	handlers := make(map[[sha256.Size]byte]http.Handler)
	var cleanups []func()
	cleanup := func() {
		for _, closeServer := range cleanups {
			closeServer()
		}
	}
	for name, client := range cfg.HTTP.Clients {
		server, closeServer, err := newServer(cfg.forClient(name, client))
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		cleanups = append(cleanups, func() {
			for session := range server.Sessions() {
				session.Close()
			}
			closeServer()
		})
		// Each handler owns its session map, including the DELETE endpoint.
		handlers[sha256.Sum256([]byte(client.Token))] = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{SessionTimeout: 30 * time.Minute})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		// Only native clients are supported. No browser origin is trusted.
		if len(r.Header.Values("Origin")) != 0 {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		handler := handlers[sha256.Sum256([]byte(token))]
		if handler == nil || len(r.Header.Values("Authorization")) != 1 || !strings.EqualFold(scheme, "Bearer") {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		r = r.Clone(r.Context())
		r.Header.Del("Authorization")
		handler.ServeHTTP(w, r)
	}), cleanup, nil
}
