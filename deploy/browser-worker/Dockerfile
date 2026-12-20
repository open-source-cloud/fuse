# Browser worker (ADR-0025, ADR-0037): Chromium through Playwright, kept out of the engine image.
# Build from the repository root:
#   docker build -f deploy/browser-worker/Dockerfile -t fuse-browser:dev .

FROM golang:1.26 AS build

WORKDIR /app

COPY go.mod go.sum ./
COPY cmd /app/cmd
COPY internal /app/internal
COPY pkg /app/pkg

# The playwright CLI version must match the playwright-go version in go.mod.
RUN go mod download \
	&& CGO_ENABLED=0 go build -o /out/fuse-browser ./cmd/fuse-browser \
	&& CGO_ENABLED=0 GOBIN=/out go install github.com/playwright-community/playwright-go/cmd/playwright@v0.5700.1

FROM ubuntu:24.04

ENV PLAYWRIGHT_DRIVER_PATH=/opt/playwright-driver \
	PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright

COPY --from=build /out/fuse-browser /out/playwright /usr/local/bin/

# Driver, Chromium and its system libraries in one layer.
RUN apt-get update \
	&& apt-get install -y --no-install-recommends ca-certificates \
	&& playwright install --with-deps chromium \
	&& rm -rf /var/lib/apt/lists/* \
	&& useradd --system --uid 10001 fuse

USER 10001

EXPOSE 9100

CMD ["fuse-browser"]
