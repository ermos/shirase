.PHONY: web build db test lint demo

DB = postgres://postgres@localhost:55432

web:
	cd web && pnpm install --frozen-lockfile && pnpm build

build: web
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o shirase .

# A throwaway PostgreSQL for the tests and the demo. "docker rm -f shirase-dev-db" removes it.
db:
	@docker start shirase-dev-db >/dev/null 2>&1 || docker run -d --name shirase-dev-db -p 127.0.0.1:55432:5432 \
		-e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_DB=shirase postgres:18-alpine >/dev/null
	@until docker exec shirase-dev-db pg_isready -q -h 127.0.0.1; do sleep 0.5; done

test: db
	TEST_DATABASE_URL=$(DB)/postgres go test -race ./...
	cd client && go test -race ./...

lint:
	golangci-lint run ./...
	golangci-lint fmt --diff ./...
	cd client && golangci-lint run ./... && golangci-lint fmt --diff ./...

# The API on :8080 with a simulated AWS. Run "pnpm dev" in web/ next to it for hot reload.
demo: db
	DEMO=1 DATABASE_URL=$(DB)/shirase go run .
