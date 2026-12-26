# Container distribution for the MCP client. Run serve on the actual desktop.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY api ./api
COPY internal ./internal
ARG TARGETOS TARGETARCH VERSION=v0.0.0-dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /agent ./cmd/desktop-agent
FROM scratch
COPY --from=builder /agent /desktop-agent
USER 65532:65532
ENTRYPOINT ["/desktop-agent"]
CMD ["mcp"]
