# face-recognition-server developer tasks
#
# Local, CGO-free loop (no inference engine; pure-Go logic + API/UI):
#   make dev-build dev-test
#
# Full build with the ONNX Runtime engine (requires a C compiler + onnxruntime):
#   make ort        # download the matching onnxruntime shared library once
#   make build
#
# Frontend:
#   make web-install web-build

GO ?= go
WEB_DIR ?= web
MODELS_DIR ?= models
ORT_VERSION ?= 1.31.0

.PHONY: build build-nocgo test test-nocgo vet web-install web-build models ort clean

## ort: fetch the onnxruntime shared library expected by onnxruntime_go
## (unpacks the pinned release into third_party and links ./onnxruntime-lib)
ort:
	ONNXRUNTIME_VERSION=$(ORT_VERSION) ./scripts/download-onnxruntime.sh

## build: full server binary with the ONNX Runtime engine (CGO required)
build:
	CGO_ENABLED=1 $(GO) build -o bin/server ./cmd/server

## build-nocgo: binary without the inference engine (health + UI only)
build-nocgo:
	CGO_ENABLED=0 $(GO) build -o bin/server-nocgo ./cmd/server

## test: run all tests with the engine enabled (CGO + onnxruntime required)
test:
	CGO_ENABLED=1 $(GO) test ./...

## test-nocgo: run pure-Go tests (default local loop)
test-nocgo:
	CGO_ENABLED=0 $(GO) test ./...

vet:
	CGO_ENABLED=0 $(GO) vet ./...

web-install:
	cd $(WEB_DIR) && pnpm install

web-build:
	cd $(WEB_DIR) && pnpm build

# the server also auto-downloads on first boot; this target stays for
# pre-warming and air-gapped hosts (Windows: scripts/download-models.ps1)
models:
	./scripts/download-models.sh $(MODELS_DIR)

clean:
	rm -rf bin $(WEB_DIR)/dist onnxruntime-lib
