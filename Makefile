.PHONY: build web-build test test-race lint dev clean

BINARY := bin/cartograph

all: build

web-install:
	@if [ ! -d web/node_modules ]; then cd web && npm install; fi

web-build: web-install
	cd web && npm run typecheck && npm run build

build: web-build
	@mkdir -p bin
	go build -o $(BINARY) ./cmd/cartograph

test:
	go test ./...

test-race:
	go test -race ./...

lint:
	go vet -stdmethods=false ./...
	cd web && npm run typecheck

dev:
	cd web && npm run dev

clean:
	rm -rf bin/ web/dist/*
	touch web/dist/.gitkeep
