# bs3d and its example configuration, and nothing else. The image is how a release reaches a host: run it once
# with the host's directories mounted and it installs the service (README, "Installing from the image").
FROM golang:1.27.5-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
ARG REVISION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${REVISION}" -o /bs3d ./cmd/bs3d

FROM scratch
COPY --from=build /bs3d /bs3d
COPY NOTICE config.example.yaml /
ENTRYPOINT ["/bs3d"]
