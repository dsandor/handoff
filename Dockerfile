FROM golang:1.24-alpine AS build
WORKDIR /src
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /handoff ./cmd/handoff

FROM gcr.io/distroless/static:nonroot
COPY --from=build /handoff /handoff
VOLUME /data
EXPOSE 8787
ENV HANDOFF_DATA=/data/handoffs.json
ENTRYPOINT ["/handoff", "serve"]
