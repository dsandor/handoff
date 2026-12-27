# The build stage runs on the builder's own platform and cross-compiles, so
# building the arm64 image on an amd64 machine needs no emulation.
FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS build
WORKDIR /src
COPY . .
ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /handoff ./cmd/handoff \
    && mkdir /data

FROM gcr.io/distroless/static:nonroot
COPY --from=build /handoff /handoff
# Owned by the image's user, so a new volume mounted here is writable.
COPY --from=build --chown=65532:65532 /data /data
VOLUME /data
EXPOSE 8787
# Tasks and tokens both live on the volume. With HANDOFF_INIT_TOKENS the
# server creates the tokens file, with one operator token, on first start.
# Show it with: handoff token -name human
ENV HANDOFF_DATA=/data/handoffs.json \
    HANDOFF_TOKENS_FILE=/data/tokens.txt \
    HANDOFF_INIT_TOKENS=1
ENTRYPOINT ["/handoff", "serve"]
