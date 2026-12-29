FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /out/labic-server ./cmd/server && mkdir /out/packages

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/labic-server /usr/local/bin/labic-server
# A new volume takes the owner of this directory.
COPY --from=build --chown=nonroot:nonroot /out/packages /var/lib/labic/packages
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/labic-server"]
