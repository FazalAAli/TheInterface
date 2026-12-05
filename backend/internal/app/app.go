package app

import (
	"backend/internal/config"

	"github.com/labstack/echo/v5"
	// scaffold:region:app-imports:start
	"backend/internal/db"
	"context"
	// scaffold:region:app-imports:end
	"fmt"
	"log"
	"os"
	"path/filepath"

	"backend/internal/brain"
	"backend/internal/ingest"
	"backend/internal/speech"
)

// App is the dependency container. Features attach as fields via the
// app-fields region and are constructed in New via the app-init region.
type App struct {
	Config *config.Config
	Mounts []func(*echo.Echo)
	// scaffold:region:app-fields:start
	DB *db.Pool
	// scaffold:region:app-fields:end
	Listener *brain.Listener
	live     *speech.Model
	seg      *speech.Segmenter
	stop     func()        // stops ingest
	ingested chan struct{} // closed when ingest has stopped calling the Listener
}

func New(cfg *config.Config) (*App, error) {
	a := &App{Config: cfg}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return nil, err
	}
	// scaffold:region:app-init:start
	database, err := db.New(context.Background(), cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	a.DB = database
	// scaffold:region:app-init:end
	if err := db.Migrate(a.DB); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	for _, p := range []string{cfg.LiveModel, cfg.MeetingModel, cfg.VADModel} {
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("model %s missing: run `just models` (or set LIVE_MODEL, MEETING_MODEL, VAD_MODEL)", p)
		}
	}
	if a.live, err = speech.LoadModel(cfg.LiveModel); err != nil {
		return nil, err
	}
	if a.seg, err = speech.NewSegmenter(cfg.VADModel); err != nil {
		return nil, err
	}
	a.Listener, err = brain.New(a.DB, brain.Options{
		DataDir:   cfg.DataDir,
		Segmenter: a.seg,
		Live:      a.live,
		// ponytail: the meeting model is never closed; it lives until the process exits.
		Meeting: func() (brain.Transcriber, error) {
			m, err := speech.LoadModel(cfg.MeetingModel)
			if err != nil {
				return nil, err
			}
			return speech.Chunked{Model: m, VADPath: cfg.VADModel}, nil
		},
		OpenRouterKey: cfg.OpenRouterKey,
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.stop, a.ingested = cancel, make(chan struct{})
	go func() {
		defer close(a.ingested)
		if err := ingest.Serve(ctx, cfg.DeviceAddr, filepath.Join(cfg.DataDir, "archive"), a.Listener); err != nil {
			log.Fatalf("ingest on %s: %v", cfg.DeviceAddr, err) // ponytail: no device link = nothing to do
		}
	}()
	return a, nil
}

// Close releases resources held by features. Features register cleanup via the
// app-close region; it runs on graceful shutdown.
func (a *App) Close() {
	if a.stop != nil {
		a.stop()
		<-a.ingested
	}
	if a.Listener != nil {
		a.Listener.Close() // waits for meeting processing
	}
	if a.live != nil {
		a.live.Close()
	}
	if a.seg != nil {
		a.seg.Close()
	}
	// scaffold:region:app-close:start
	_ = a.DB.Close()
	// scaffold:region:app-close:end
}
