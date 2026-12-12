package overlay

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"tsubame/internal/chat"
	"tsubame/internal/config"
	"tsubame/internal/hub"
)

//go:embed index.html
var assets embed.FS

type Server struct {
	addr     string
	hub      *hub.Hub
	settings func() config.OverlaySettings
}

func New(addr string, messages *hub.Hub, settings func() config.OverlaySettings) *Server {
	if settings == nil {
		settings = func() config.OverlaySettings {
			return config.OverlaySettings{
				ChatDisplay: config.ChatDisplay{
					FontSize: 19, ChatGap: 5, ShowUsername: true, ShowDisplayName: true,
					PlatformIndicator: "bar", PlatformIndicatorStyle: "rounded", ShowPlatformIcon: true, ShowTime: true,
					BackgroundOpacity: 88, CornerRadius: 9, RailWidth: 3, BackgroundMode: "fit", StackPosition: "bottom",
					EnterAnimation: "slide-left", ExitAnimation: "fade", AnimationDuration: 180,
				},
				SelfName: "You", SelfColor: "#ffffff",
			}
		}
	}
	return &Server{addr: addr, hub: messages, settings: settings}
}

func (s *Server) ListenAndServe(ctx context.Context) error {
	if err := ValidateAddress(s.addr); err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		data, err := assets.ReadFile("index.html")
		if err != nil {
			http.Error(w, "overlay unavailable", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(data)
	})
	mux.HandleFunc("/events", s.events)
	mux.HandleFunc("/settings", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(s.settings())
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	server := &http.Server{Addr: s.addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	err := server.ListenAndServe()
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming is unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	updates, history, cancel := s.hub.SubscribeWithHistory()
	defer cancel()
	for _, message := range history {
		if message.LocalEcho && !message.Confirmed {
			continue
		}
		if err := writeEvent(w, message); err != nil {
			return
		}
	}
	flusher.Flush()
	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case message, open := <-updates:
			if !open {
				return
			}
			if message.LocalEcho && !message.Confirmed {
				continue
			}
			if err := writeEvent(w, message); err != nil {
				return
			}
			flusher.Flush()
		case <-keepalive.C:
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func writeEvent(w io.Writer, message chat.Message) error {
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: message\ndata: %s\n\n", data)
	return err
}

func ValidateAddress(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid overlay address %q: %w", addr, err)
	}
	ip := net.ParseIP(host)
	if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("overlay must bind to loopback (for example 127.0.0.1:8099), not %q", host)
	}
	return nil
}
