# Multi-stage build: small runtime image for the ARM k3s nodes.
#  - stage 1: compile with golang (matches the golang:1.26 image already on the-bear)
#  - stage 2: scratch + static binary + CA bundle for outbound TLS
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /goproxy .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /goproxy /goproxy
EXPOSE 8080
ENTRYPOINT ["/goproxy"]
