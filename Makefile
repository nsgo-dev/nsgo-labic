.PHONY: test build run test-db agent-dist

test:
	go vet ./...
	go test ./...

build:
	go build -o bin/labic-server ./cmd/server

run:
	go run ./cmd/server

test-db:
	LABIC_TEST_DATABASE_URL=$${LABIC_TEST_DATABASE_URL:-postgres://labic:labic@localhost:5432/labic?sslmode=disable} go test -p 1 ./internal/store ./cmd/server -run TestPostgres -count=1

agent-dist:
	@mkdir -p bin/dist/linux-amd64 bin/dist/linux-arm64 bin/dist/darwin-amd64 bin/dist/darwin-arm64 bin/dist/windows-amd64 bin/dist/windows-arm64
	GOOS=linux GOARCH=amd64 go build -o bin/dist/linux-amd64/labic-agent ./cmd/agent
	GOOS=linux GOARCH=arm64 go build -o bin/dist/linux-arm64/labic-agent ./cmd/agent
	GOOS=darwin GOARCH=amd64 go build -o bin/dist/darwin-amd64/labic-agent ./cmd/agent
	GOOS=darwin GOARCH=arm64 go build -o bin/dist/darwin-arm64/labic-agent ./cmd/agent
	GOOS=windows GOARCH=amd64 go build -o bin/dist/windows-amd64/labic-agent.exe ./cmd/agent
	GOOS=windows GOARCH=arm64 go build -o bin/dist/windows-arm64/labic-agent.exe ./cmd/agent
