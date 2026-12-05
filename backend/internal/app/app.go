package app

import (
	"backend/internal/config"

	"github.com/labstack/echo/v5"
	// scaffold:region:app-imports:start
	"context"
	"backend/internal/db"
	// scaffold:region:app-imports:end
)

// App is the dependency container. Features attach as fields via the
// app-fields region and are constructed in New via the app-init region.
type App struct {
	Config *config.Config
	Mounts []func(*echo.Echo)
	// scaffold:region:app-fields:start
	DB *db.Pool
	// scaffold:region:app-fields:end
}

func New(cfg *config.Config) (*App, error) {
	a := &App{Config: cfg}
	// scaffold:region:app-init:start
	database, err := db.New(context.Background())
	if err != nil {
		return nil, err
	}
	a.DB = database
	// scaffold:region:app-init:end
	return a, nil
}

// Close releases resources held by features. Features register cleanup via the
// app-close region; it runs on graceful shutdown.
func (a *App) Close() {
	// scaffold:region:app-close:start
	_ = a.DB.Close()
	// scaffold:region:app-close:end
}
