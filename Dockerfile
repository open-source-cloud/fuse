# The build stage runs on the builder's own platform and compiles for the target one. Compiling
# arm64 under emulation takes most of an hour.
FROM --platform=$BUILDPLATFORM golang:1.26 AS build

ARG TARGETOS TARGETARCH

WORKDIR /app

COPY go.mod go.sum ./

COPY cmd /app/cmd
COPY internal /app/internal
COPY pkg /app/pkg

# Install swag v2, generate Swagger 2.0 docs, and build (single layer for smaller image / Sonar Docker rules).
RUN go mod download \
	&& go install github.com/swaggo/swag/v2/cmd/swag@latest \
	&& swag init -g main.go -o docs/ -d ./cmd/fuse,./internal/handlers,./internal/dtos,./internal/workflow,./pkg/workflow \
	&& CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -o bin/fuse /app/cmd/fuse/main.go

## Runnable container

# Debian instead of distroless: ocr/tesseract runs the tesseract program, which needs shared
# libraries and language data (ADR-0045). --list-langs fails the build if it cannot start.
FROM debian:12-slim AS runnable

RUN apt-get update \
	&& apt-get install -y --no-install-recommends ca-certificates tzdata tesseract-ocr tesseract-ocr-eng tesseract-ocr-por \
	&& rm -rf /var/lib/apt/lists/* \
	&& groupadd --gid 65532 nonroot \
	&& useradd --uid 65532 --gid 65532 --home-dir /home/nonroot --create-home --shell /usr/sbin/nologin nonroot \
	&& tesseract --list-langs

COPY --from=build /app/bin/fuse /

# The same user id as the distroless image, in numbers so Kubernetes can check runAsNonRoot.
USER 65532:65532

EXPOSE 9090

CMD ["/fuse", "server", "-l", "debug", "-p", "9090"]
