FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY cmd cmd
COPY internal internal
ARG TARGETOS=linux
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /mcp-readonly ./cmd/mcp-readonly

FROM scratch
COPY --from=build /mcp-readonly /mcp-readonly
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/mcp-readonly"]
