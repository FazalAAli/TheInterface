package config

import (
	"os"
	"path/filepath"

	"github.com/joho/godotenv"
)

type Config struct {
	Port            string
	FrontendBaseURL string
	Env             string
	// scaffold:region:config-fields:start
	// scaffold:region:config-fields:end
	DeviceAddr    string // ingest TCP address the desk mic connects to
	DataDir       string // archive/, meetings/ and the default database
	DatabaseURL   string
	LiveModel     string // whisper ggml: live per-utterance transcription
	MeetingModel  string // whisper ggml: meeting re-transcription, loaded on the first meeting
	VADModel      string // Silero VAD onnx
	OpenRouterKey string
}

func Load() (*Config, error) {
	godotenv.Load()

	port := os.Getenv("PORT")
	if port == "" {
		port = "8000"
	}

	env := os.Getenv("ENV")
	if env == "" {
		env = "development"
	}

	data := or(os.Getenv("DATA_DIR"), "data")
	return &Config{
		Port:            port,
		FrontendBaseURL: os.Getenv("FRONTEND_BASE_URL"),
		Env:             env,
		// scaffold:region:config-load:start
		// scaffold:region:config-load:end
		DeviceAddr:    or(os.Getenv("DEVICE_ADDR"), ":8081"),
		DataDir:       data,
		DatabaseURL:   or(os.Getenv("DATABASE_URL"), filepath.Join(data, "listener.db")),
		LiveModel:     or(os.Getenv("LIVE_MODEL"), "models/ggml-small.en-q8_0.bin"),
		MeetingModel:  or(os.Getenv("MEETING_MODEL"), "models/ggml-large-v3-turbo-q8_0.bin"),
		VADModel:      or(os.Getenv("VAD_MODEL"), "models/silero_vad.onnx"),
		OpenRouterKey: os.Getenv("OPENROUTER_API_KEY"),
	}, nil
}

func or(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
