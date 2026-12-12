GOWORK ?= off
export GOWORK

.PHONY: setup check build
setup:
	LEFTHOOK=0 pnpm install --frozen-lockfile
generate:
	node scripts/generate.mjs
check-generated:
	node scripts/generate.mjs --check
check: check-generated
	test -n "$(STUHELPER_PROFILES_TEST_DSN)"
	pnpm exec stuhelper-check repository
	pnpm exec stuhelper-check contracts
	pnpm run check:docs
	pnpm exec stuhelper-check standards --gates=go-pgxpool,go-sqlc,go-outbox,go-etag --require-l3-cache --require-outbox
	test -z "$$(gofmt -l .)"
	go vet ./...
	go test -race -count=1 ./...
	go build ./...
	pnpm exec stuhelper-check workflows
build:
	go build ./...
