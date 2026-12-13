VERSION ?= dev
OUT ?= awaitok

.PHONY: binary image
binary:
	CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=$(VERSION)" -o "$(OUT)" ./cmd/awaitok

image:
	docker build --build-arg VERSION=$(VERSION) -t awaitok:$(VERSION) .
