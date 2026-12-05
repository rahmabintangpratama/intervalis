.PHONY: ui-install ui-check ui-build test build compose-up compose-down

ui-install:
	cd ui && npm ci

ui-check:
	cd ui && npm run check

ui-build:
	cd ui && npm run build

test:
	go test ./...

build: ui-build
	go build ./cmd/core ./cmd/runner

compose-up:
	docker compose up --build -d

compose-down:
	docker compose down
