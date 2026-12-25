# The build stage runs on the builder's own platform and compiles for the target one. Compiling
# arm64 under emulation takes most of an hour.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build

ARG TARGETOS TARGETARCH
# What `fuse --version` answers.
ARG VERSION=dev

WORKDIR /app

COPY go.mod go.sum ./

COPY cmd /app/cmd
COPY internal /app/internal
COPY pkg /app/pkg

# Install swag v2, generate Swagger 2.0 docs, and build (single layer for smaller image / Sonar Docker rules).
RUN go mod download \
	&& go install github.com/swaggo/swag/v2/cmd/swag@latest \
	&& swag init -g main.go -o docs/ -d ./cmd/fuse,./internal/handlers,./internal/chatserver,./internal/dtos,./internal/datamodel,./internal/testset,./internal/workflow,./pkg/workflow \
	&& CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -ldflags "-X github.com/open-source-cloud/fuse/internal/app/cli.version=$VERSION" -o bin/fuse /app/cmd/fuse/main.go

## Runnable container

# Alpine instead of distroless: ocr/tesseract runs the tesseract program, which needs shared
# libraries and language data (ADR-0045, ADR-0053). The upgrade takes security fixes newer than the
# base image. --list-langs fails the build if tesseract cannot start.
FROM alpine:3.25 AS runnable

RUN apk upgrade --no-cache \
	&& apk add --no-cache ca-certificates tzdata tesseract-ocr tesseract-ocr-data-eng tesseract-ocr-data-osd tesseract-ocr-data-por \
	&& addgroup -g 65532 nonroot \
	&& adduser -D -u 65532 -G nonroot -h /home/nonroot -s /sbin/nologin nonroot \
	&& tesseract --list-langs

COPY --from=build /app/bin/fuse /

# The same user id as the distroless image, in numbers so Kubernetes can check runAsNonRoot.
USER 65532:65532

EXPOSE 9090

CMD ["/fuse", "server"]
