.PHONY: test build run test-db

test:
	go vet ./...
	go test ./...

build:
	go build -o bin/labic ./cmd/server

run:
	go run ./cmd/server

test-db:
	LABIC_TEST_DATABASE_URL=$${LABIC_TEST_DATABASE_URL:-postgres://labic:labic@localhost:5432/labic?sslmode=disable} go test ./internal/store -run TestPostgres -count=1
