# The machine of one NSGo Cloud build. deploy/runner-image.sh makes it, as it makes the image for Compute Engine.
# Build it from the repository root:
#   docker build -f deploy/build-runner.Dockerfile -t labic-build-runner .
# --build-arg TARGETS="linux_x64" fills the caches for fewer targets, which takes less time.
FROM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS runner
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-X main.version=$VERSION" -o /labic-build-runner ./cmd/build-runner

FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c
COPY deploy/versions.env deploy/runner-image.sh deploy/try-builds.sh deploy/install-cloud-signing.sh deploy/nsgo-cloud-sign /tmp/recipe/
ARG TARGETS=
RUN /tmp/recipe/runner-image.sh $TARGETS && rm -r /tmp/recipe
COPY --from=runner /labic-build-runner /usr/local/bin/labic-build-runner
USER builder
# A read-only module cache would stop the runner from deleting its workspace.
ENV GOFLAGS=-modcacherw
ENTRYPOINT ["/usr/local/bin/labic-build-runner"]
