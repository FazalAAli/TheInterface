set shell := ["bash", "-uc"]

# List available tasks
default:
    @just --list

# scaffold:region:recipes:start
# Regenerate Go + TS code from proto
gen:
    cd proto && buf generate

# Run the Go backend
dev-backend:
    cd backend && go run ./cmd/server

# Build the Go backend
build-backend:
    cd backend && go build ./...
# Install frontend dependencies
install:
    cd frontend && bun install

# Run the frontend dev server
dev-frontend:
    cd frontend && bun dev

# Build the frontend
build-frontend:
    cd frontend && bun run build
# Run backend and frontend together
dev:
    #!/usr/bin/env bash
    trap 'kill 0' EXIT INT TERM
    just dev-backend &
    just dev-frontend &
    wait

# Build backend and frontend
build:
    just build-backend
    just build-frontend
# Run the Go backend with hot reload (air)
watch:
    cd backend && air
# Generate Go from SQL (sqlc)
db-gen:
    cd backend && sqlc generate

# Apply database migrations
db-migrate:
    cd backend && set -a && source .env && set +a && goose -dir migrations sqlite3 "$DATABASE_URL" up

# Create a new migration
db-migrate-new name:
    cd backend && goose -dir migrations create {{name}} sql
# scaffold:region:recipes:end

# Download speech models into backend/models (whisper ggml q8_0 + Silero VAD onnx)
models:
    #!/usr/bin/env bash
    set -euo pipefail
    mkdir -p backend/models && cd backend/models
    get() { [ -s "$1" ] || { curl -fL --retry 3 -o "$1.part" "$2" && mv "$1.part" "$1"; }; }
    hf=https://huggingface.co/ggerganov/whisper.cpp/resolve/main
    get ggml-small.en-q8_0.bin "$hf/ggml-small.en-q8_0.bin"
    get ggml-large-v3-turbo-q8_0.bin "$hf/ggml-large-v3-turbo-q8_0.bin"
    get silero_vad.onnx https://github.com/snakers4/silero-vad/raw/v6.2.3/src/silero_vad/data/silero_vad.onnx
    ls -lh
