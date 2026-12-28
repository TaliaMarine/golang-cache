# Minimal image for `golang-cache proxy`: a static, CGO-free binary on
# distroless, nothing else. (direct/client modes are normally run as a
# plain binary inside a CI job/runner image, not from this image — but
# nothing stops you from using it for those too.)

FROM golang:1.27.5-bookworm AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=dev

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
    -o /out/golang-cache ./cmd/golang-cache

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/golang-cache /usr/bin/golang-cache
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/usr/bin/golang-cache"]
CMD ["proxy"]
