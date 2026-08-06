.PHONY: build test migrate lint docker-up docker-down tidy

GO=go
MODULE=github.com/codereview/agent
BINARY_API=bin/api
BINARY_WORKER=bin/worker

build:
	$(GO) build -o $(BINARY_API) ./cmd/api/...
	$(GO) build -o $(BINARY_WORKER) ./cmd/worker/...

tidy:
	$(GO) mod tidy

test:
	$(GO) test ./... -v -timeout 5m

lint:
	golangci-lint run ./...

migrate:
	@echo "Running migrations..."
	$(GO) run ./cmd/migrate/... up

docker-up:
	docker-compose up -d
	@echo "Waiting for services..."
	@sleep 3
	@echo "Services ready."

docker-down:
	docker-compose down

clean:
	rm -rf bin/

.DEFAULT_GOAL := build
