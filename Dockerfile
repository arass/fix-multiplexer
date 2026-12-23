ARG VERSION=dev
ARG COMMIT=unknown
FROM golang:1.27.3 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION
ARG COMMIT
ARG BUILT_AT=unknown
RUN CGO_ENABLED=0 go build -trimpath -buildvcs=false \
    -ldflags "-X fix-multiplexer/internal/buildinfo.version=$VERSION -X fix-multiplexer/internal/buildinfo.commit=$COMMIT -X fix-multiplexer/internal/buildinfo.builtAt=$BUILT_AT" \
    -o /fix-multiplexer ./cmd/fix-multiplexer
RUN mkdir -p /state/upstream /state/downstream && chmod 700 /state /state/upstream /state/downstream

FROM build AS test
RUN test -z "$(gofmt -l cmd internal scripts)"
RUN go vet ./...
RUN go test -short -coverprofile=/tmp/coverage.out ./...
RUN go run ./scripts/check-coverage.go /tmp/coverage.out
RUN go test -race -tags=integration ./...
RUN go test -race -tags=soak ./internal/gateway -run TestRoutingSoak -timeout=60s

FROM gcr.io/distroless/static-debian12:nonroot
ARG VERSION
ARG COMMIT
LABEL org.opencontainers.image.title="FIX Multiplexer" \
      org.opencontainers.image.version="$VERSION" \
      org.opencontainers.image.revision="$COMMIT" \
      org.opencontainers.image.description="FIX 4.4 session multiplexer and application gateway" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.vendor="Informed Technology Business Solutions LLC"
WORKDIR /app
COPY --from=build /fix-multiplexer /app/fix-multiplexer
COPY config/example.yaml /app/config/example.yaml
COPY spec /app/spec
COPY third_party /app/third_party
COPY THIRD_PARTY_NOTICES.md /app/THIRD_PARTY_NOTICES.md
COPY LICENSE /app/LICENSE
COPY --from=build --chown=65532:65532 /state /app/state
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 CMD ["/app/fix-multiplexer", "-config", "/app/config/example.yaml", "-probe", "live"]
ENTRYPOINT ["/app/fix-multiplexer"]
