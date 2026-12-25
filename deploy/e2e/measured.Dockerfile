# The engine built to be measured, not to be used: it counts the lines it runs and looks for data
# races, which makes it slower. The race detector needs glibc, so it does not run on Alpine.
FROM golang:1.27

RUN apt-get update \
	&& apt-get install -y --no-install-recommends tesseract-ocr tesseract-ocr-eng tesseract-ocr-osd tesseract-ocr-por \
	&& rm -rf /var/lib/apt/lists/*

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY cmd /app/cmd
COPY internal /app/internal
COPY pkg /app/pkg
COPY docs/docs.go /app/docs/docs.go

RUN go build -race -cover -covermode=atomic -coverpkg=./cmd/...,./internal/...,./pkg/... -o /fuse ./cmd/fuse

# A race does not stop the engine: the test ends, and scripts/check-races.sh reads the log.
ENV GOCOVERDIR=/coverage GORACE="halt_on_error=0 exitcode=0"

EXPOSE 9090

CMD ["/fuse", "server"]
