# Fuse with FFmpeg, for the functions of fuse/pkg/media. The Fuse image leaves it out because its
# Alpine build is under the GPL, and it adds 120 MB that few people use (ADR-0108).
ARG FUSE_IMAGE=uranustechnologies/fuse:latest
FROM ${FUSE_IMAGE}

USER root
RUN apk add --no-cache ffmpeg \
	&& ffmpeg -version

USER 65532:65532
